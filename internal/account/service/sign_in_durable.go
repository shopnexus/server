package service

import (
	"errors"
	"fmt"
	"net/netip"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/contact"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/restatex"
)

// ProvenSignIn is an address a token proved outside Restate, a guess at
// an email code for the flow to judge, or a quick account's sign-up.
// Neither the token nor the code enters Restate, whose journal the admin
// API can read. Key is the client's Idempotency-Key.
type ProvenSignIn struct {
	Address *contact.Address `json:"address,omitempty"`
	Guess   *CodeGuess       `json:"guess,omitempty"`
	Quick   *QuickSignUp     `json:"quick,omitempty"`
	Key     uuid.UUID        `json:"key,omitzero"`
}

// QuickSignUp is a dev stack's one-tap sign-up from the client address IP.
type QuickSignUp struct {
	IP netip.Addr `json:"ip"`
}

// SignInResult names the account Account.SignIn starts a session of. Tokens
// never enter Restate. A refusal travels as data.
type SignInResult struct {
	AccountID uuid.UUID     `json:"account_id"`
	IsNew     bool          `json:"is_new"`
	Quick     bool          `json:"quick,omitempty"`
	Refused   *apperr.Error `json:"refused,omitempty"`
}

func (r SignInResult) Refusal() *apperr.Error { return r.Refused }

// SignIn finds or creates the account of a proven phone number or email
// address. A new account and
// its credentials are written in one transaction, so a sign-up that loses the
// number to another one in between writes nothing. Any other failure is
// retried.
type SignIn struct {
	Prefix      string
	Accounts    repository.Accounts
	Credentials repository.Credentials
	Challenges  repository.Challenges
	Quotas      repository.Quotas
	Now         func() time.Time
}

// signInService is the SignIn service's name without the prefix.
const signInService = "SignIn"

func (s SignIn) ServiceName() string { return s.Prefix + signInService }

// foundIdentity is FindIdentity's answer as the journal keeps it.
type foundIdentity struct {
	Ref   domain.IdentityRef `json:"ref"`
	Found bool               `json:"found"`
}

// accountStatus is the found account's status, and whether its sign-up
// carried this request's key.
type accountStatus struct {
	Status   domain.Status `json:"status"`
	SignedUp bool          `json:"signed_up"`
	Quick    bool          `json:"quick,omitempty"`
}

// findIdentity looks up the identity of addr in a step. SignIn and
// Reauthenticate call it.
func findIdentity(ctx restate.Context, credentials repository.Credentials, addr contact.Address) (foundIdentity, error) {
	f, err := restate.Run(ctx, func(rc restate.RunContext) (foundIdentity, error) {
		ref, stepErr := credentials.FindIdentity(rc, domain.Kind(addr.Kind()), addr.Value())
		if errors.Is(stepErr, repository.ErrNotFound) {
			return foundIdentity{}, nil
		}
		if stepErr != nil {
			return foundIdentity{}, fmt.Errorf("find identity: %w", stepErr)
		}
		return foundIdentity{Ref: ref, Found: true}, nil
	})
	if err != nil {
		return foundIdentity{}, fmt.Errorf("look up identity: %w", err)
	}
	return f, nil
}

// Run is UC-ACC-01, steps 2 and 3.
func (s SignIn) Run(ctx restate.Context, in ProvenSignIn) (SignInResult, error) {
	at, err := restatex.Now(ctx, s.Now)
	if err != nil {
		return SignInResult{}, err
	}
	var addr contact.Address
	switch {
	case in.Quick != nil:
		// A quick account: the client address and the whole stack each
		// within their quota, then the number the key names.
		if refused, admitErr := admit(ctx, s.Quotas, "quick:"+addressKey(in.Quick.IP), in.Key, at, quickAddressRules, quickRefusal); admitErr != nil || refused != nil {
			return SignInResult{Refused: refused}, admitErr
		}
		if refused, admitErr := admit(ctx, s.Quotas, "quick:all", in.Key, at, quickStackRules, quickRefusal); admitErr != nil || refused != nil {
			return SignInResult{Refused: refused}, admitErr
		}
		addr = domain.QuickPhone(in.Key)
	case in.Guess != nil:
		// A1. Judge the code; E6, E7, E8 a wrong, locked or stale code.
		proved, refused, judgeErr := judgeGuess(ctx, s.Challenges, *in.Guess, domain.PurposeSignIn, nil, in.Key, at)
		if judgeErr != nil || refused != nil {
			return SignInResult{Refused: refused}, judgeErr
		}
		addr = proved.Address
	default:
		addr = *in.Address
	}

	// 3. Find the account that holds the address.
	f, err := findIdentity(ctx, s.Credentials, addr)
	if err != nil {
		return SignInResult{}, err
	}

	if f.Found {
		// A retry of the sign-up that made the account answers is_new as
		// the first request did.
		st, err := restate.Run(ctx, func(rc restate.RunContext) (accountStatus, error) {
			a, stepErr := s.Accounts.Get(rc, f.Ref.AccountID)
			if stepErr != nil {
				return accountStatus{}, fmt.Errorf("get account status: %w", stepErr)
			}
			signedUp, stepErr := s.Credentials.SignedUpWith(rc, f.Ref.AccountID, in.Key)
			if stepErr != nil {
				return accountStatus{}, fmt.Errorf("check the sign-up key: %w", stepErr)
			}
			return accountStatus{Status: a.Status(at), SignedUp: signedUp, Quick: a.Quick()}, nil
		})
		if err != nil {
			return SignInResult{}, fmt.Errorf("get account status: %w", err)
		}
		switch {
		case in.Quick != nil && !st.SignedUp:
			// Another account holds the number: the client tries a new key.
			return SignInResult{Refused: apperr.ErrTryAgain}, nil
		case in.Quick == nil && st.Quick:
			// A real number that a quick account drew stays its own.
			return SignInResult{Refused: domain.ErrQuickNumber}, nil
		default:
		}
		switch st.Status {
		case domain.StatusSuspended:
			// A4 · BR-MOD-02: signed in, the person can read why and ask support.
		case domain.StatusDeleted:
			// E10
			// The identity was found before Erase deleted it with the
			// account; the person's retry finds no identity and signs up.
			return SignInResult{Refused: apperr.ErrTryAgain}, nil
		case domain.StatusActive:
		default: // the CHECK on accounts.status allows no other status
		}
		// last_used_at is a hint for the dormant check. A lost race or an
		// identity removed meanwhile costs nothing, so the step ignores both.
		markWrite := restatex.NewID(ctx, at)
		if err := restate.RunVoid(ctx, func(rc restate.RunContext) error {
			c, stepErr := s.Credentials.Get(rc, f.Ref.AccountID)
			if stepErr == nil {
				stepErr = c.MarkUsed(f.Ref.IdentityID, at)
			}
			if stepErr == nil {
				stepErr = restatex.Ignore(s.Credentials.Save(rc, &c, markWrite), repository.ErrConflict)
			}
			stepErr = restatex.Ignore(stepErr, domain.ErrUnknownIdentity)
			return restatex.Ignore(stepErr, repository.ErrNotFound)
		}); err != nil {
			return SignInResult{}, fmt.Errorf("mark identity used: %w", err)
		}
		return SignInResult{AccountID: f.Ref.AccountID, IsNew: st.SignedUp, Quick: st.Quick}, nil
	}

	// A2. No account holds the address: sign up.
	accountID, identityID, eventID := restatex.NewID(ctx, at), restatex.NewID(ctx, at), restatex.NewID(ctx, at)
	a, err := domain.New(accountID, "", at)
	if err != nil {
		return SignInResult{}, fmt.Errorf("new account: %w", err)
	}
	if in.Quick != nil {
		a = domain.NewQuick(accountID, domain.QuickName(in.Key), at)
	}
	c := domain.NewCredentials(accountID, domain.NewIdentity(identityID, addr, at), at)
	created := events.Event{ID: eventID, Kind: events.AccountCreated, SubjectID: accountID, OccurredAt: at}
	taken, err := restate.Run(ctx, func(rc restate.RunContext) (bool, error) {
		return restatex.Outcome(s.Credentials.SignUp(rc, a, c, in.Key, created), domain.ErrIdentityTaken)
	})
	if err != nil {
		return SignInResult{}, fmt.Errorf("create account: %w", err)
	}
	// E10 · BR-ACC-05
	if taken {
		// Another sign-up took the identity between the lookup and the
		// insert, and the transaction wrote nothing: the client tries again.
		return SignInResult{Refused: apperr.ErrTryAgain}, nil
	}
	return SignInResult{AccountID: accountID, IsNew: true, Quick: a.Quick()}, nil
}

var (
	// quickAddressRules and quickStackRules cap the quick accounts of one
	// client address and of the whole stack, over the last 24 hours.
	quickAddressRules = []domain.Rule{{Window: 24 * time.Hour, Max: 20}}
	quickStackRules   = []domain.Rule{{Window: 24 * time.Hour, Max: 200}}
)

func quickRefusal(domain.Rule) *apperr.Error { return domain.ErrQuickLimit }
