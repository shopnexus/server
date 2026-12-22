// Package payment takes a payer to a payment gateway's page and reads what
// the gateway reports: SePay's payment gateway, written from its public API
// docs and SDKs, and Fake, which reports as SePay does and stands in for it
// in development and tests.
package payment

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"uuid"
)

// Gateway names the gateway a payment went through: sepay, or fake.
type Gateway string

const (
	SePay     Gateway = "sepay"
	FakeSePay Gateway = "fake"
)

var (
	// ErrBadKey is an IPN whose secret key does not check.
	ErrBadKey = errors.New("payment: the IPN's secret key does not check")
	// ErrNotFound is a payment the gateway does not know: the payer never
	// opened its page.
	ErrNotFound = errors.New("payment: the gateway does not know the payment")
	// ErrRefused is a request the gateway refused; the error carries its
	// HTTP status and message.
	ErrRefused = errors.New("payment: the gateway refused the request")
)

// RefusedError is ErrRefused with the gateway's HTTP status and message.
type RefusedError struct {
	Status  int
	Message string
}

func (e RefusedError) Error() string {
	return ErrRefused.Error() + ": HTTP " + strconv.Itoa(e.Status) + " " + e.Message
}

func (RefusedError) Is(target error) bool { return target == ErrRefused }

// Order is what a payment page charges. ReturnURL is where the gateway
// sends the payer back, whatever the result.
type Order struct {
	ID          uuid.UUID
	Amount      int64 // in đồng
	Description string
	English     bool
	ReturnURL   string
}

// Ref is the gateway's order reference of a payment (SePay's
// order_invoice_number): its ID without hyphens.
func Ref(id uuid.UUID) string { return strings.ReplaceAll(id.String(), "-", "") }

// IDOf reads a payment's ID back from its Ref; false for another string.
func IDOf(ref string) (uuid.UUID, bool) {
	if len(ref) != 32 {
		return uuid.UUID{}, false
	}
	id, err := uuid.Parse(ref[0:8] + "-" + ref[8:12] + "-" + ref[12:16] + "-" + ref[16:20] + "-" + ref[20:])
	return id, err == nil
}

// Form is what the payer's browser sends to open a payment page: Fields,
// in their order, to Action with Method.
type Form struct {
	Method string
	Action string
	Fields []Field
}

// Field is one form field.
type Field struct{ Name, Value string }

// Status is where the gateway says a payment is.
type Status string

const (
	// Pending is a payment the payer may still pay.
	Pending Status = "pending"
	// Paid is a payment whose money arrived.
	Paid Status = "paid"
	// Cancelled is a payment the gateway no longer takes money for.
	Cancelled Status = "cancelled"
)

// Result is a payment as the gateway reports it. Code is the gateway's own
// status (SePay's order_status), OrderID its own ID of the payment, Method
// how the payer paid.
type Result struct {
	Ref     string
	Amount  int64 // in đồng
	Status  Status
	Code    string
	OrderID string
	Method  string
}

// Client is one gateway.
type Client interface {
	// Gateway names the gateway the payments it makes are kept under.
	Gateway() Gateway
	// Form opens o's payment page.
	Form(o Order) Form
	// Verify checks an IPN's secret key and reads its body; ErrBadKey when
	// the key does not check.
	Verify(key string, body []byte) (Result, error)
	// Query asks the gateway what became of payment ref; ErrNotFound when
	// it does not know it.
	Query(ctx context.Context, ref string) (Result, error)
	// Cancel closes payment ref at the gateway so it takes no money later;
	// ErrNotFound when it does not know it.
	Cancel(ctx context.Context, ref string) error
}
