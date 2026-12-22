package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// SePayClient is SePay's payment gateway for one merchant: the checkout
// form, the IPN and the order API. PayURL is the checkout's origin
// (https://pay.sepay.vn, or pay-sandbox), APIURL the order API's
// (https://pgapi.sepay.vn, or pgapi-sandbox). SecretKey signs the form and
// the API calls; IPNKey is the key SePay sends in X-Secret-Key. Neither is
// ever logged.
type SePayClient struct {
	MerchantID, SecretKey, IPNKey string
	PayURL, APIURL                string
	HTTP                          *http.Client
}

var _ Client = SePayClient{}

func (SePayClient) Gateway() Gateway { return SePay }

// signed are the fields SePay checks the signature over, in the order the
// form sends them.
var signed = map[string]bool{
	"merchant": true, "currency": true, "order_amount": true, "operation": true, "order_description": true,
	"order_invoice_number": true, "success_url": true, "error_url": true, "cancel_url": true,
}

// sign is SePay's form signature: the signed fields with a value, as
// name=value in the form's order joined by commas, HMAC-SHA256 under the
// secret key, in base64.
func sign(secret string, fields []Field) string {
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if signed[f.Name] && f.Value != "" && f.Value != "0" {
			parts = append(parts, f.Name+"="+f.Value)
		}
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strings.Join(parts, ",")))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// Form is SePay's checkout form, posted to /v1/checkout/init, in the
// order SePay's SDKs send it, since SePay signs the fields as they come.
// The payer comes back to ReturnURL on success, error and cancel alike.
func (c SePayClient) Form(o Order) Form {
	lang := "vi"
	if o.English {
		lang = "en"
	}
	unsigned := [...]Field{
		{"merchant", c.MerchantID},
		{"currency", "VND"},
		{"order_amount", strconv.FormatInt(o.Amount, 10)},
		{"operation", "PURCHASE"},
		{"order_description", o.Description},
		{"order_invoice_number", Ref(o.ID)},
		{"success_url", o.ReturnURL},
		{"error_url", o.ReturnURL},
		{"cancel_url", o.ReturnURL},
		{"lang", lang},
	}
	fields := append(unsigned[:], Field{"signature", sign(c.SecretKey, unsigned[:])})
	return Form{Method: http.MethodPost, Action: c.PayURL + "/v1/checkout/init", Fields: fields}
}

// Verify checks X-Secret-Key against the IPN key, then reads the body.
func (c SePayClient) Verify(key string, body []byte) (Result, error) {
	if c.IPNKey == "" || !hmac.Equal([]byte(key), []byte(c.IPNKey)) {
		return Result{}, ErrBadKey
	}
	return readIPN(body)
}

// amount is a decimal SePay writes as a string or a number, such as
// "15000.00": whole đồng.
type amount int64

func (a *amount) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	whole, frac, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || strings.Trim(frac, "0") != "" {
		return fmt.Errorf("read the amount %s: not whole đồng", b)
	}
	*a = amount(n)
	return nil
}

// order is SePay's order, as the IPN and the order API write it.
type order struct {
	OrderID       string `json:"order_id"`
	Status        string `json:"order_status"`
	Amount        amount `json:"order_amount"`
	InvoiceNumber string `json:"order_invoice_number"`
}

// result reads SePay's order_status: CAPTURED is paid, CANCELLED takes no
// money; any other, such as AUTHENTICATION_NOT_NEEDED, still may.
func (o order) result(method string) Result {
	r := Result{Ref: o.InvoiceNumber, Amount: int64(o.Amount), Status: Pending, Code: o.Status, OrderID: o.OrderID, Method: method}
	switch o.Status {
	case "CAPTURED":
		r.Status = Paid
	case "CANCELLED":
		r.Status = Cancelled
	default:
	}
	return r
}

// readIPN reads an IPN's body. Only ORDER_PAID reports a payment; any
// other notification, such as a card's TRANSACTION_VOID, reads as pending.
func readIPN(body []byte) (Result, error) {
	var n struct {
		Type        string `json:"notification_type"`
		Order       order  `json:"order"`
		Transaction struct {
			Method string `json:"payment_method"`
		} `json:"transaction"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return Result{}, fmt.Errorf("read SePay's IPN: %w", err)
	}
	r := n.Order.result(n.Transaction.Method)
	if n.Type != "ORDER_PAID" {
		r.Status = Pending
	}
	return r, nil
}

// call sends an order API request with Basic auth and reads the answer's
// body; 404 is ErrNotFound, any other error status RefusedError.
func (c SePayClient) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode SePay %s: %w", path, err)
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.APIURL+path, in)
	if err != nil {
		return nil, fmt.Errorf("build SePay %s: %w", path, err)
	}
	req.SetBasicAuth(c.MerchantID, c.SecretKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call SePay %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, fmt.Errorf("read SePay %s: %w", path, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("SePay %s: HTTP %d", path, resp.StatusCode)
	case resp.StatusCode >= http.StatusBadRequest:
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return nil, RefusedError{Status: resp.StatusCode, Message: e.Message}
	default:
		return raw, nil
	}
}

// Query reads the order's detail (GET /v1/order/detail/{invoice}).
func (c SePayClient) Query(ctx context.Context, ref string) (Result, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v1/order/detail/"+url.PathEscape(ref), nil)
	if err != nil {
		return Result{}, err
	}
	var a struct {
		Data *struct {
			order

			Transactions []struct {
				Method string `json:"payment_method"`
			} `json:"transactions"`
		} `json:"data"`
	}
	if err = json.Unmarshal(raw, &a); err != nil {
		return Result{}, fmt.Errorf("decode SePay's order: %w", err)
	}
	if a.Data == nil || a.Data.InvoiceNumber != ref {
		return Result{}, ErrNotFound
	}
	method := ""
	if len(a.Data.Transactions) > 0 {
		method = a.Data.Transactions[0].Method
	}
	return a.Data.result(method), nil
}

// Cancel cancels the order (POST /v1/order/cancel), which SePay offers for
// QR payments.
func (c SePayClient) Cancel(ctx context.Context, ref string) error {
	_, err := c.call(ctx, http.MethodPost, "/v1/order/cancel", map[string]string{"order_invoice_number": ref})
	return err
}
