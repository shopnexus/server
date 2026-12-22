package payment

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"uuid"
)

// FakeKey is the fake's IPN secret key; anyone may know it, as anyone may
// press its buttons.
const FakeKey = "dev"

// Fake is SePay in development and tests. Its payment page is the server's
// dev page at PagesURL/{id}, whose Pay button sends the IPN SePay would.
// It knows no payment when asked and cancels none. With
// PAYMENT_SEPAY=fake the server serves the page.
type Fake struct {
	// PagesURL is the dev page's address without the payment's ID.
	PagesURL string
}

var _ Client = Fake{}

func (Fake) Gateway() Gateway { return FakeSePay }

// Form opens the fake's page, carrying the return URL's query, so the page
// sends the payer back as the gateway would.
func (f Fake) Form(o Order) Form {
	form := Form{Method: http.MethodGet, Action: f.PagesURL + "/" + o.ID.String()}
	if u, err := url.Parse(o.ReturnURL); err == nil {
		for name, values := range u.Query() {
			for _, v := range values {
				form.Fields = append(form.Fields, Field{Name: name, Value: v})
			}
		}
	}
	return form
}

func (Fake) Verify(key string, body []byte) (Result, error) {
	if key != FakeKey {
		return Result{}, ErrBadKey
	}
	return readIPN(body)
}

func (Fake) Query(context.Context, string) (Result, error) { return Result{}, ErrNotFound }

func (Fake) Cancel(context.Context, string) error { return ErrNotFound }

// IPN is the body SePay sends once the payer pays the payment id of
// amount at now, with the fields the server reads.
func (Fake) IPN(id uuid.UUID, amount int64, now time.Time) []byte {
	orderID := "FAKE-" + strconv.FormatInt(now.UnixMilli()%100_000_000, 10)
	b, err := json.Marshal(map[string]any{
		"timestamp": now.Unix(), "notification_type": "ORDER_PAID",
		"order": map[string]string{
			"order_id": orderID, "order_status": "CAPTURED", "order_currency": "VND",
			"order_amount": strconv.FormatInt(amount, 10) + ".00", "order_invoice_number": Ref(id),
		},
		"transaction": map[string]string{
			"payment_method": "BANK_TRANSFER", "transaction_id": orderID, "transaction_type": "PAYMENT",
			"transaction_status": "APPROVED", "transaction_amount": strconv.FormatInt(amount, 10),
		},
	})
	if err != nil {
		panic(fmt.Sprintf("encode the fake IPN: %v", err))
	}
	return b
}
