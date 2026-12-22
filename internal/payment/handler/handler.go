// Package handler serves module payment's HTTP API: the checkout and
// return pages, the gateway's IPN, and the fake gateway's payment page.
package handler

import (
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"uuid"

	"github.com/shopnexus/server/internal/payment/domain"
	"github.com/shopnexus/server/internal/payment/service"
	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/provider/payment"
)

type Handler struct {
	svc service.Service
	log *slog.Logger
	// website is the website's origin, where ?to=web goes back; empty
	// sends everyone to the app.
	website string
}

func New(svc service.Service, log *slog.Logger, website string) *Handler {
	return &Handler{svc: svc, log: log, website: website}
}

// Register adds the payment pages and the gateway's IPN, open to anyone,
// and with the fake the dev payment page.
func (h *Handler) Register(r *httpx.Router, fake bool) {
	r.Handle("GET /v1/payments/{id}/checkout", http.HandlerFunc(h.Checkout))
	r.Handle("GET /v1/payments/{id}/return", http.HandlerFunc(h.Return))
	r.Handle("POST /v1/payments/sepay/ipn", http.HandlerFunc(h.Notify))
	if fake {
		r.Handle("GET /v1/dev/payments/{id}", http.HandlerFunc(h.DevPage))
		r.Handle("POST /v1/dev/payments/{id}", http.HandlerFunc(h.DevPay))
	}
}

// maxIPN caps an IPN's body; SePay's is about a kilobyte.
const maxIPN = 64 << 10

// notifyAnswer is the IPN's answer body.
type notifyAnswer struct {
	Success bool `json:"success"`
}

// Notify serves SePay's IPN: 200 once there is nothing to send again, 401
// for a wrong X-Secret-Key, 500 for a fault here, which SePay retries.
func (h *Handler) Notify(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxIPN))
	if err != nil {
		h.log.WarnContext(r.Context(), "read a payment report", "err", err)
		httpx.Respond(w, http.StatusOK, notifyAnswer{Success: false})
		return
	}
	status := http.StatusInternalServerError
	switch h.svc.Notify(r.Context(), r.Header.Get("X-Secret-Key"), body) {
	case service.NotifyDone:
		status = http.StatusOK
	case service.NotifyBadKey:
		status = http.StatusUnauthorized
	case service.NotifyRetry:
	default:
	}
	httpx.Respond(w, status, notifyAnswer{Success: status == http.StatusOK})
}

// page is what the return and dev pages show.
type page struct {
	Lang, Title, Text, Button string
	// Link is the app's own scheme, which html/template would refuse.
	Link        template.URL
	Amount      string
	Pay, Cancel string
	// Form is the gateway's checkout form, which the page sends at once.
	Form *payment.Form
}

// pageText is each language's text of the pages.
var pageText = map[locale.Tag]map[string]string{
	locale.Vietnamese: {
		"paid": "Đã thanh toán", "paid_text": "ShopNexus đã nhận tiền. Gói của bạn bắt đầu ngay.",
		"failed": "Chưa thanh toán", "failed_text": "Giao dịch chưa thành công nên bạn chưa bị trừ tiền.",
		"pending": "Đang chờ xác nhận", "pending_text": "Cổng thanh toán chưa báo kết quả. ShopNexus sẽ cập nhật sau ít phút.",
		"unknown": "Không tìm thấy giao dịch", "unknown_text": "Liên kết này không còn đúng. Mở ShopNexus để xem lại.",
		"open": "Mở ShopNexus", "dev": "Cổng thanh toán thử", "pay": "Thanh toán", "cancel": "Hủy",
		"checkout": "Đang mở trang thanh toán", "checkout_text": "Nếu trang không tự mở, bấm Tiếp tục.", "continue": "Tiếp tục",
		"closed": "Lần thanh toán đã đóng", "closed_text": "Lần thanh toán này đã hết hạn hoặc đã xong. Mở ShopNexus để xem lại.",
	},
	locale.English: {
		"paid": "Paid", "paid_text": "ShopNexus received the money. Your package starts now.",
		"failed": "Not paid", "failed_text": "The payment did not go through, so nothing was charged.",
		"pending": "Waiting for confirmation", "pending_text": "The gateway has not reported the result yet. ShopNexus updates in a few minutes.",
		"unknown": "Payment not found", "unknown_text": "This link is no longer valid. Open ShopNexus to check.",
		"open": "Open ShopNexus", "dev": "Test payment gateway", "pay": "Pay", "cancel": "Cancel",
		"checkout": "Opening the payment page", "checkout_text": "If the page does not open, tap Continue.", "continue": "Continue",
		"closed": "Payment closed", "closed_text": "This payment has expired or is already done. Open ShopNexus to check.",
	},
}

var tmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>body{font-family:system-ui,sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem;color:#1b1f1e;background:#fff}
a,button{display:block;width:100%;box-sizing:border-box;margin-top:1rem;padding:.8rem;border-radius:.6rem;border:0;font-size:1rem;text-align:center;text-decoration:none}
a,button.pay{background:#0f766e;color:#fff}button.cancel{background:#e6eeec;color:#1b1f1e}</style></head>
<body><h1>{{.Title}}</h1>{{if .Amount}}<p><strong>{{.Amount}}</strong></p>{{end}}<p>{{.Text}}</p>
{{if .Link}}<a href="{{.Link}}">{{.Button}}</a><script>location.href={{.Link}}</script>{{end}}
{{if .Pay}}<form method="post"><button class="pay" name="result" value="pay">{{.Pay}}</button>
<button class="cancel" name="result" value="cancel">{{.Cancel}}</button></form>{{end}}
{{with .Form}}<form id="checkout" method="{{.Method}}" action="{{.Action}}">{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}
<button class="pay">{{$.Button}}</button></form><script>document.getElementById("checkout").submit()</script>{{end}}
</body></html>`))

func (h *Handler) render(w http.ResponseWriter, r *http.Request, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := tmpl.Execute(w, p); err != nil {
		h.log.WarnContext(r.Context(), "write payment page", "err", err)
	}
}

type paymentPath struct {
	ID uuid.UUID `json:"-" path:"id"`
}

// pagePath is a page's payment and where it was opened: to=web for the
// website, anything else for the app.
type pagePath struct {
	ID uuid.UUID `json:"-" path:"id"`
	To string    `json:"-" query:"to"`
}

// back is where a page sends the payer: shopnexus://{path} for the app,
// or the website's /{path}, under /en for English.
func (h *Handler) back(in pagePath, lang locale.Tag, path string) template.URL {
	if in.To != "web" || h.website == "" {
		return template.URL("shopnexus://" + path) //nolint:gosec // built from stored IDs
	}
	prefix := "/"
	if lang == locale.English {
		prefix = "/en/"
	}
	return template.URL(h.website + prefix + path) //nolint:gosec // the configured origin and stored IDs
}

// Checkout serves the page the app opens: it posts the gateway's checkout
// form at once, or says the payment is closed.
func (h *Handler) Checkout(w http.ResponseWriter, r *http.Request) {
	var in pagePath
	if err := httpx.Bind(r, &in); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	lang := locale.Negotiate(w, r)
	t := pageText[lang]
	form, err := h.svc.Checkout(r.Context(), in.ID, lang == locale.English, in.To == "web")
	if errors.Is(err, domain.ErrNotFound) {
		h.render(w, r, page{Lang: string(lang), Title: t["closed"], Text: t["closed_text"], Button: t["open"], Link: h.back(in, lang, "")})
		return
	}
	if err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	h.render(w, r, page{Lang: string(lang), Title: t["checkout"], Text: t["checkout_text"], Button: t["continue"], Form: &form})
}

// Return serves the page the gateway sends the payer back to. It opens the
// app at the product the payment was for, shopnexus://{product}/{id}, or
// with to=web the website's /{product}/{id}.
func (h *Handler) Return(w http.ResponseWriter, r *http.Request) {
	var in pagePath
	if err := httpx.Bind(r, &in); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	lang := locale.Negotiate(w, r)
	t := pageText[lang]
	ret, err := h.svc.Returned(r.Context(), in.ID)
	if err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	p := page{Lang: string(lang), Title: t["unknown"], Text: t["unknown_text"], Button: t["open"], Link: h.back(in, lang, "")}
	if ret.Found {
		key := "pending"
		switch ret.Payment.Status {
		case domain.StatusPaid:
			key = "paid"
		case domain.StatusFailed, domain.StatusExpired:
			key = "failed"
		case domain.StatusPending:
		default:
		}
		p.Title, p.Text = t[key], t[key+"_text"]
		p.Link = h.back(in, lang, string(ret.Payment.Product)+"/"+ret.Payment.ProductID.String())
	}
	h.render(w, r, p)
}

// DevPage serves the fake's payment page.
func (h *Handler) DevPage(w http.ResponseWriter, r *http.Request) {
	var in paymentPath
	if err := httpx.Bind(r, &in); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	p, err := h.svc.DevPayment(r.Context(), in.ID)
	if err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	lang := locale.Negotiate(w, r)
	t := pageText[lang]
	h.render(w, r, page{Lang: string(lang), Title: t["dev"], Amount: locale.Money(lang, p.Amount), Pay: t["pay"], Cancel: t["cancel"]})
}

// DevPay pays or cancels at the fake, then sends the browser to the return
// page as SePay does.
func (h *Handler) DevPay(w http.ResponseWriter, r *http.Request) {
	var in pagePath
	if err := httpx.Bind(r, &in); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	if err := h.svc.DevPay(r.Context(), in.ID, r.PostFormValue("result") == "pay"); err != nil {
		httpx.WriteError(w, r, h.log, err)
		return
	}
	back := "/v1/payments/" + in.ID.String() + "/return"
	if in.To == "web" {
		back += "?to=web"
	}
	w.Header().Set("Location", back)
	w.WriteHeader(http.StatusSeeOther)
}
