// Package service holds module account's use cases: accounts, suspensions,
// blocks, follows and addresses, and signing in with a phone number Firebase
// verified, a Google account or an email code, with the sessions and tokens
// it starts. Signing in and mailing codes run on Restate, in the
// *_durable.go files; Account reaches them through restatex.Caller. Its
// handlers and the modules that call account use Service.
package service

import (
	"context"
	"log/slog"
	"net/netip"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/platform/locale"

	"github.com/shopnexus/server/internal/platform/mailview"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/account/repository"
	mediasvc "github.com/shopnexus/server/internal/media/service"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/platform/contact"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/restatex"
)

// Service is module account's contract.
type Service interface {
	// SignIn checks a proof, finds or creates the account and starts a
	// session.
	//
	// UC-ACC-01 · NFR-IDEM-01
	SignIn(ctx context.Context, in SignInInput) (SignedIn, error)
	// SignUpQuick makes a dev stack's quick account and starts its session.
	SignUpQuick(ctx context.Context, in QuickInput) (SignedIn, error)
	// QuickLeft is how many quick accounts the client address may still
	// make, and when the next one frees up when none.
	QuickLeft(ctx context.Context, ip netip.Addr) (QuickQuota, error)
	// Refresh rotates a refresh token.
	//
	// UC-ACC-02 · NFR-SEC-01
	Refresh(ctx context.Context, refreshToken string) (domain.Tokens, error)
	// Reauthenticate checks a proof of the caller's own account without
	// creating one, renews the sign-in time of the caller's session and
	// returns an access token that carries the new time.
	//
	// UC-ACC-02 · BR-ACC-02
	Reauthenticate(ctx context.Context, in ReauthenticateInput) (domain.AccessToken, error)
	// DeleteCurrentSession revokes the caller's session.
	//
	// UC-ACC-02
	DeleteCurrentSession(ctx context.Context, p authn.Principal) error
	// DeleteOtherSessions signs out every session of the caller's account
	// but the caller's own.
	//
	// UC-ACC-02 · BR-ACC-04
	DeleteOtherSessions(ctx context.Context, p authn.Principal) error
	// DeleteSession signs one of the caller's devices out.
	//
	// UC-ACC-02
	DeleteSession(ctx context.Context, p authn.Principal, id uuid.UUID) error
	// ListSessions lists the caller's devices, newest first.
	//
	// UC-ACC-02
	ListSessions(ctx context.Context, p authn.Principal, req page.Request) (page.Page[SessionItem], error)
	// ActiveSessions returns which of ids are neither revoked nor expired;
	// notification pushes only to their tokens.
	ActiveSessions(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error)

	// Get reads an account.
	Get(ctx context.Context, id uuid.UUID) (AccountView, error)
	// GetMany reads the accounts among ids, keyed by ID; an unknown ID is
	// left out.
	GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]AccountView, error)
	// Update changes the display name, bio, avatar and away mode of an
	// account that may write.
	//
	// UC-ACC-06 · NFR-CONC-01
	Update(ctx context.Context, id uuid.UUID, in UpdateInput) (AccountView, error)
	// Status is the account's status in force now: active, suspended (a
	// suspension that has not lapsed) or deleted. A module that refuses a
	// write answers status.Refusal(); a Restate step returns the status, so
	// the flow can return the refusal as data.
	Status(ctx context.Context, id uuid.UUID) (domain.Status, error)
	// Away reports whether the account is in away mode now; deal refuses a
	// buyer's offer, accept or COD request on its listings then.
	Away(ctx context.Context, id uuid.UUID) (bool, error)
	// Erase deletes the account: the row stays without a name, bio or
	// avatar, its credentials, addresses, blocks and follows go, its
	// sessions are revoked and account.deleted is written. A suspension in
	// force is domain.ErrSuspended; a deleted account changes nothing.
	//
	// UC-ACC-09
	Erase(ctx context.Context, id uuid.UUID) error
	// Touch records that the people of ids have the app open now.
	Touch(ctx context.Context, ids []uuid.UUID) error
	// ConsoleAccount reads one account as console members see it.
	ConsoleAccount(ctx context.Context, id uuid.UUID) (ConsoleAccount, error)
	// ConsoleAccountsOf reads the accounts among ids as console members see
	// them, keyed by ID; an unknown ID is left out.
	ConsoleAccountsOf(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]ConsoleAccount, error)
	// ConsoleAccounts lists accounts as console members see them, newest first.
	ConsoleAccounts(ctx context.Context, p page.Request) (page.Page[ConsoleAccount], error)
	// SuspendedAccounts lists the accounts whose suspension is in force now,
	// as console members see them: the suspension that ends soonest first,
	// those without an end last.
	SuspendedAccounts(ctx context.Context, p page.Request) (page.Page[ConsoleAccount], error)
	// SuspendedCount is how many accounts SuspendedAccounts lists in all.
	SuspendedCount(ctx context.Context) (int, error)
	// CountByStatus counts the accounts created at or after since, the zero
	// time for all, in each status now; ShopNexus's own account is left out.
	CountByStatus(ctx context.Context, since time.Time) (map[domain.Status]int, error)
	// Suspend stops an account from writing and records account.suspend.
	Suspend(ctx context.Context, in SuspendInput) (ConsoleAccount, error)
	// Unsuspend lifts a suspension and records account.unsuspend.
	Unsuspend(ctx context.Context, id uuid.UUID, by audit.Actor) (ConsoleAccount, error)
	// Block stops blocked and blocker from reaching each other and deletes
	// the follows between them; blocking again changes nothing.
	//
	// UC-ACC-05 · BR-ACC-01
	Block(ctx context.Context, blocker, blocked uuid.UUID) error
	// Unblock lifts blocker's block; the follows it deleted stay deleted.
	//
	// UC-ACC-05
	Unblock(ctx context.Context, blocker, blocked uuid.UUID) error
	// Blocked reports a block between a and b, in either direction.
	Blocked(ctx context.Context, a, b uuid.UUID) (bool, error)
	// BlockedWith lists the accounts on either side of account's blocks;
	// discovery leaves their listings out of account's searches.
	BlockedWith(ctx context.Context, account uuid.UUID) ([]uuid.UUID, error)
	// Blocks lists the accounts blocker blocks, newest block first.
	//
	// UC-ACC-05
	Blocks(ctx context.Context, blocker uuid.UUID, p page.Request) (page.Page[BlockView], error)
	// Follow makes follower follow followed; following again changes
	// nothing. A block either way is domain.ErrBlocked.
	Follow(ctx context.Context, follower, followed uuid.UUID) error
	Unfollow(ctx context.Context, follower, followed uuid.UUID) error
	// Following reports whether follower follows followed.
	Following(ctx context.Context, follower, followed uuid.UUID) (bool, error)
	// FollowerCount is how many accounts follow followed.
	FollowerCount(ctx context.Context, followed uuid.UUID) (int, error)
	// Follows lists the accounts follower follows, newest follow first.
	Follows(ctx context.Context, follower uuid.UUID, p page.Request) (page.Page[FollowView], error)
	// Followers lists the accounts that follow followed, newest follow
	// first.
	Followers(ctx context.Context, followed uuid.UUID, p page.Request) (page.Page[Follower], error)
	// HasPhone reports whether the account has a phone identity. Another
	// module that requires one answers domain.ErrPhoneRequired when it has
	// not; a Restate step returns the bool, so the flow refuses as data.
	HasPhone(ctx context.Context, id uuid.UUID) (bool, error)
	// QuickSince is when a live quick account signed up; nil for any other
	// account, or one gone or deleted.
	QuickSince(ctx context.Context, id uuid.UUID) (*time.Time, error)
	// Contacts returns each account's phone number, or its email address
	// without one, for the console to tell unnamed accounts apart.
	Contacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// FindByContact returns the account holding the email address or the
	// phone number q.
	FindByContact(ctx context.Context, q string) (uuid.UUID, bool, error)
	// Identities lists an account's sign-in methods.
	Identities(ctx context.Context, accountID uuid.UUID) ([]Identity, error)
	// Locale is the language the account's pushes and mail are written in.
	Locale(ctx context.Context, id uuid.UUID) (locale.Tag, error)
	// Mailbox is where the account's mail goes and the language it is
	// written in; Address is empty for an account without an email.
	Mailbox(ctx context.Context, id uuid.UUID) (Mailbox, error)
	// Me reads the caller's own account with its identities.
	//
	// UC-ACC-06
	Me(ctx context.Context, id uuid.UUID) (MeView, error)
	// AddIdentity adds the identity kind an account lacks, from a proof.
	//
	// UC-ACC-08 · BR-ACC-04 · BR-ACC-05
	AddIdentity(ctx context.Context, in AddIdentityInput) (IdentitiesView, error)
	// SendEmailCode mails a six-digit code to an address: a sign-in code,
	// or with AccountID one that adds the address to that account.
	//
	// UC-ACC-01 · UC-ACC-08 · BR-ACC-02
	SendEmailCode(ctx context.Context, in SendEmailCodeInput) (EmailCodeView, error)

	// The address book: only the owner reads or changes an address; any
	// other caller gets domain.ErrAddressNotFound.

	// Addresses lists owner's addresses, the default first, then the
	// newest.
	//
	// UC-ACC-07
	Addresses(ctx context.Context, owner uuid.UUID) ([]AddressView, error)
	// Address reads one of owner's addresses; module deal copies it into
	// an order.
	Address(ctx context.Context, owner, id uuid.UUID) (AddressView, error)
	// CreateAddress adds an address under the request's key, or refuses an
	// account at domain.MaxAddresses with domain.ErrAddressLimit. The first
	// address becomes the default, and so does one added with makeDefault.
	// A key owner used already returns the address that request added and
	// moves no default.
	//
	// UC-ACC-07 · NFR-IDEM-01
	CreateAddress(ctx context.Context, owner, key uuid.UUID, d domain.AddressDraft, makeDefault bool) (AddressView, error)
	// UpdateAddress replaces an address with d; with makeDefault it also
	// becomes the default.
	//
	// UC-ACC-07
	UpdateAddress(ctx context.Context, owner, id uuid.UUID, d domain.AddressDraft, makeDefault bool) (AddressView, error)
	// SetDefaultAddress makes one of owner's addresses the default.
	//
	// UC-ACC-07
	SetDefaultAddress(ctx context.Context, owner, id uuid.UUID) error
	// DeleteAddress removes an address; when it was the default, the newest
	// remaining one becomes the default.
	//
	// UC-ACC-07
	DeleteAddress(ctx context.Context, owner, id uuid.UUID) error
}

// TokenVerifier checks a sign-in token and returns the address it proves:
// provider/firebase for phone tokens and provider/google for Google ID
// tokens in the app. A token that fails a check is an *apperr.Error of
// kind KindUnauthenticated, which is how SignIn answers it.
type TokenVerifier interface {
	Verify(ctx context.Context, token string) (contact.Address, error)
}

// Deps is what New builds Account from. Media makes avatars and their URLs.
type Deps struct {
	Accounts    repository.Accounts
	Follows     repository.Follows
	Addresses   repository.Addresses
	Credentials repository.Credentials
	Sessions    repository.Sessions
	Signer      domain.Signer
	Phones      TokenVerifier
	Google      TokenVerifier
	Challenges  repository.Challenges
	Quotas      repository.Quotas
	Codes       domain.Codes
	Mail        mailview.Mailer
	Media       mediasvc.Service
	// Forget forgets other modules' copies of an erased account's contact
	// data; nil when none keeps any.
	Forget PersonalForgetter
	// Ingress and Prefix reach this process's Restate services.
	Ingress *ingress.Client
	Prefix  string
	Now     func() time.Time
	Log     *slog.Logger
}

// Account implements Service in this process.
type Account struct {
	d Deps

	signIn         restatex.Caller[ProvenSignIn, SignInResult]
	emailCodeSend  restatex.Caller[EmailCodeInput, EmailCodeResult]
	addIdentity    restatex.Caller[AddIdentityRun, AddIdentityResult]
	reauthenticate restatex.Caller[ReauthenticateRun, ReauthenticateResult]
}

var _ Service = (*Account)(nil)

// runHandler is the handler of each of account's Restate services.
const runHandler = "Run"

// New builds Account from d.
func New(d Deps) *Account {
	return &Account{
		d:      d,
		signIn: restatex.Caller[ProvenSignIn, SignInResult]{Ingress: d.Ingress, Service: d.Prefix + signInService, Handler: runHandler},
		emailCodeSend: restatex.Caller[EmailCodeInput, EmailCodeResult]{
			Ingress: d.Ingress, Service: d.Prefix + emailCodeSendService, Handler: runHandler,
		},
		addIdentity: restatex.Caller[AddIdentityRun, AddIdentityResult]{
			Ingress: d.Ingress, Service: d.Prefix + addIdentityService, Handler: runHandler,
		},
		reauthenticate: restatex.Caller[ReauthenticateRun, ReauthenticateResult]{
			Ingress: d.Ingress, Service: d.Prefix + reauthenticateService, Handler: runHandler,
		},
	}
}

// Durable returns the Restate services Account calls, for Mount to bind.
func (s *Account) Durable() []restate.ServiceDefinition {
	return []restate.ServiceDefinition{
		restate.Reflect(SignIn{
			Prefix: s.d.Prefix, Accounts: s.d.Accounts, Credentials: s.d.Credentials, Challenges: s.d.Challenges, Quotas: s.d.Quotas, Now: s.d.Now,
		}),
		restate.Reflect(EmailCodeSend{
			Prefix: s.d.Prefix, Quotas: s.d.Quotas, Challenges: s.d.Challenges, Codes: s.d.Codes, Mail: s.d.Mail, Now: s.d.Now, Log: s.d.Log,
		}),
		restate.Reflect(AddIdentity{Prefix: s.d.Prefix, Challenges: s.d.Challenges, Credentials: s.d.Credentials, Now: s.d.Now}),
		restate.Reflect(Reauthenticate{Prefix: s.d.Prefix, Credentials: s.d.Credentials, Challenges: s.d.Challenges, Now: s.d.Now}),
	}
}
