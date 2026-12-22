package payment_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/shopnexus/server/internal/provider/payment"
)

var id = uuid.MustParse("01a21bbc-e287-7ef6-8327-39161ffc0d61")

const ref = "01a21bbce2877ef6832739161ffc0d61"

// The form carries SePay's fields in the SDKs' order and signs those with
// a value, as name=value joined by commas, HMAC-SHA256 in base64; lang is
// not signed.
func TestSePayForm(t *testing.T) {
	t.Parallel()
	c := payment.SePayClient{MerchantID: "SP-TEST-1", SecretKey: "spsk_test_x", PayURL: "https://pay-sandbox.sepay.vn"}
	f := c.Form(payment.Order{ID: id, Amount: 15_000, Description: "ShopNexus", English: true, ReturnURL: "https://api.test/r"})
	if f.Method != http.MethodPost || f.Action != "https://pay-sandbox.sepay.vn/v1/checkout/init" {
		t.Fatalf("form %+v", f)
	}
	names := make([]string, 0, len(f.Fields))
	got := map[string]string{}
	for _, field := range f.Fields {
		names = append(names, field.Name)
		got[field.Name] = field.Value
	}
	if want := "merchant currency order_amount operation order_description order_invoice_number success_url error_url cancel_url lang signature"; strings.Join(names, " ") != want {
		t.Fatalf("fields %v", names)
	}
	data := "merchant=SP-TEST-1,currency=VND,order_amount=15000,operation=PURCHASE,order_description=ShopNexus," +
		"order_invoice_number=" + ref + ",success_url=https://api.test/r,error_url=https://api.test/r,cancel_url=https://api.test/r"
	m := hmac.New(sha256.New, []byte("spsk_test_x"))
	m.Write([]byte(data))
	if got["signature"] != base64.StdEncoding.EncodeToString(m.Sum(nil)) || got["lang"] != "en" {
		t.Fatalf("signed %v", got)
	}
	if back, ok := payment.IDOf(payment.Ref(id)); !ok || back != id || payment.Ref(id) != ref {
		t.Fatalf("ref %v %v", back, ok)
	}
	if _, ok := payment.IDOf("nope"); ok {
		t.Fatal("read a bad ref")
	}
}

// An IPN reads only with the IPN key; ORDER_PAID of a captured order is
// paid, in whole đồng whether written as a string or a number, and any
// other notification is pending.
func TestSePayVerify(t *testing.T) {
	t.Parallel()
	c := payment.SePayClient{IPNKey: "ipn-key"}
	body := `{"timestamp":1,"notification_type":"ORDER_PAID","order":{"order_id":"SEPAY-1","order_status":"CAPTURED",` +
		`"order_amount":"15000.00","order_invoice_number":"` + ref + `"},"transaction":{"payment_method":"BANK_TRANSFER"}}`
	if _, err := c.Verify("other", []byte(body)); !errors.Is(err, payment.ErrBadKey) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := (payment.SePayClient{}).Verify("", []byte(body)); !errors.Is(err, payment.ErrBadKey) {
		t.Fatalf("no key set: %v", err)
	}
	r, err := c.Verify("ipn-key", []byte(body))
	if err != nil || r != (payment.Result{Ref: ref, Amount: 15_000, Status: payment.Paid, Code: "CAPTURED", OrderID: "SEPAY-1", Method: "BANK_TRANSFER"}) {
		t.Fatalf("paid %+v %v", r, err)
	}
	void := strings.Replace(strings.Replace(body, "ORDER_PAID", "TRANSACTION_VOID", 1), `"15000.00"`, "15000", 1)
	if r, err = c.Verify("ipn-key", []byte(void)); err != nil || r.Status != payment.Pending || r.Amount != 15_000 {
		t.Fatalf("void %+v %v", r, err)
	}
	if _, err = c.Verify("ipn-key", []byte(strings.Replace(body, "15000.00", "15000.50", 1))); err == nil {
		t.Fatal("read a part of a đồng")
	}
}

// The order API takes Basic auth: a known order reads its status, 404 is
// ErrNotFound, another 4xx a refusal, and a cancel posts the invoice.
func TestSePayOrders(t *testing.T) {
	t.Parallel()
	var cancelled string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "SP-TEST-1" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/order/detail/" + ref:
			_, _ = io.WriteString(w, `{"data":{"order_id":"SEPAY-9","order_invoice_number":"`+ref+`","order_status":"CANCELLED",`+
				`"order_amount":"15000.00","transactions":[{"payment_method":"NAPAS_BANK_TRANSFER"}]}}`)
		case "POST /v1/order/cancel":
			b, _ := io.ReadAll(r.Body)
			cancelled = string(b)
			_, _ = io.WriteString(w, `{"message":"ok"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := payment.SePayClient{MerchantID: "SP-TEST-1", SecretKey: "secret", APIURL: srv.URL, HTTP: srv.Client()}
	r, err := c.Query(t.Context(), ref)
	if err != nil || r.Status != payment.Cancelled || r.OrderID != "SEPAY-9" || r.Method != "NAPAS_BANK_TRANSFER" || r.Amount != 15_000 {
		t.Fatalf("query %+v %v", r, err)
	}
	if _, err = c.Query(t.Context(), strings.Repeat("0", 32)); !errors.Is(err, payment.ErrNotFound) {
		t.Fatalf("unknown order: %v", err)
	}
	if err = c.Cancel(t.Context(), ref); err != nil || cancelled != `{"order_invoice_number":"`+ref+`"}` {
		t.Fatalf("cancel %q %v", cancelled, err)
	}
	bad := c
	bad.SecretKey = "wrong"
	if _, err = bad.Query(t.Context(), ref); !errors.Is(err, payment.ErrRefused) {
		t.Fatalf("wrong secret: %v", err)
	}
}
