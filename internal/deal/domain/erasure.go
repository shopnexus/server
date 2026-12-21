package domain

import "time"

// KeepRecipientsFor is how long after an account's deletion its orders
// keep the recipient's name, phone and street.
const KeepRecipientsFor = 365 * 24 * time.Hour

// PartyLeft ends what a deleted account leaves open on the deal, by the
// system: a pending order is cancelled, an open price taken back with the
// address it copied. A shipped order stays; erasure refuses a deletion
// while one exists. It reports whether the deal changed.
func (d *Deal) PartyLeft(now time.Time) bool {
	if o := d.openOrder(); o != nil {
		if o.Status != OrderPending {
			return false
		}
		d.cancelOrder(System, CancelListingClosed, now)
		return true
	}
	if d.s.Open == nil {
		return false
	}
	d.s.Open = nil
	d.record(MoveListingClosed, System, 0, now)
	return true
}
