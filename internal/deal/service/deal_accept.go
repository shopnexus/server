package service

import (
	"context"
	"uuid"
)

// Accept is UC-DEAL-02, step 4: it runs DealAccept, then reads the deal
// with its new pending order.
func (s *Deals) Accept(ctx context.Context, caller, id uuid.UUID, price int64, key uuid.UUID) (DealView, error) {
	in := AcceptInput{Caller: caller, DealID: id, Price: price, Key: key}
	if _, err := s.accept.Call(ctx, in); err != nil {
		return DealView{}, err
	}
	return s.Get(ctx, caller, id)
}
