package service

import (
	"fmt"
	"uuid"

	restate "github.com/restatedev/sdk-go"

	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/restatex"
)

// dealAccept is the DealAccept service's name without the prefix.
const dealAccept = "DealAccept"

// AcceptInput names the seller, the deal, the price the seller saw and
// the seller's request key, if any.
type AcceptInput struct {
	Caller uuid.UUID `json:"caller"`
	DealID uuid.UUID `json:"deal_id"`
	Price  int64     `json:"price"`
	Key    uuid.UUID `json:"key,omitzero"`
}

// DealAccept takes the buyer's open offer on the seller's word: the deal
// agrees at its price and opens the pending order to the address the
// offer copied, then schedules the seller's timeout.
type DealAccept struct{ Deals *Deals }

func (s DealAccept) ServiceName() string { return s.Deals.d.Prefix + dealAccept }

// Run is UC-DEAL-02, step 4.
func (s DealAccept) Run(ctx restate.Context, in AcceptInput) (FlowResult, error) {
	at, err := restatex.Now(ctx, s.Deals.d.Now)
	if err != nil {
		return FlowResult{}, err
	}
	// A retry of an accept that opened its order answers as the first did.
	m, err := loadStep(ctx, s.Deals, in.Caller, in.DealID, in.Key)
	if err != nil || m.Refused != nil || m.Moved {
		return FlowResult{Refused: m.Refused}, err
	}
	// E1 · BR-MOD-02
	status, err := restate.Run(ctx, func(rc restate.RunContext) (restatex.Refused, error) {
		st, stepErr := s.Deals.d.Accounts.Status(rc, in.Caller)
		if stepErr != nil {
			return restatex.Refused{}, fmt.Errorf("read account status: %w", stepErr)
		}
		return restatex.Refused{Refusal: st.Refusal()}, nil
	})
	if err != nil {
		return FlowResult{}, fmt.Errorf("read the seller: %w", err)
	}
	if status.Refusal != nil {
		return FlowResult{Refused: status.Refusal}, nil //nolint:nilerr // A business refusal goes back as data.
	}
	// E5, E7 and E9 are the domain's refusals. The move claims the request
	// key in the same save.
	d := domain.RestoreDeal(m.Deal)
	order := restatex.NewID(ctx, at)
	if err = d.Accept(m.By, order, in.Price, facts(m.Listing), at); err != nil {
		return FlowResult{Refused: apperr.From(err)}, nil
	}
	refused, err := saveStep(ctx, s.Deals.d.Deals, &d, in.Key, at)
	if err != nil {
		return FlowResult{}, err
	}
	if refused != nil {
		// A racing try of this accept that saved first answers as it did.
		moved, movedErr := keyMovedStep(ctx, s.Deals.d.Deals, refused, in.DealID, m.By, in.Key)
		if movedErr != nil || moved {
			return FlowResult{}, movedErr
		}
		return FlowResult{Refused: refused}, nil
	}
	// UC-DEAL-06 A1: the seller's timeout.
	restate.ServiceSend(ctx, s.Deals.d.Prefix+orderTimers, "SellerTimeout").
		Send(OrderRef{DealID: in.DealID, OrderID: order}, restate.WithDelay(s.Deals.d.Waits.Seller))
	return FlowResult{}, nil
}
