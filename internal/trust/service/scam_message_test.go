package service_test

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	chatdomain "github.com/shopnexus/server/internal/chat/domain"
	chatrepo "github.com/shopnexus/server/internal/chat/repository"
	mediasvc "github.com/shopnexus/server/internal/media/service"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/repository"
	"github.com/shopnexus/server/internal/trust/scammodel"
	"github.com/shopnexus/server/internal/trust/service"
)

// fakeFacts tells new_account for every suspect, or fails.
type fakeFacts struct{ err error }

func (f fakeFacts) Signals(_ context.Context, _ uuid.UUID, _ domain.Window, now time.Time) ([]domain.Signal, error) {
	if f.err != nil {
		return nil, f.err
	}
	s, _ := domain.NewAccountSignal(now.Add(-time.Hour), now)
	return []domain.Signal{s}, nil
}

// album serves one photo by key.
type album struct {
	mediasvc.Service

	key   string
	photo []byte
}

func (a album) ReadPhoto(_ context.Context, key string) ([]byte, error) {
	if key != a.key {
		return nil, errors.New("no such object")
	}
	return a.photo, nil
}

func qrPhoto(t *testing.T, text string) []byte {
	t.Helper()
	img, err := qrcode.NewQRCodeWriter().Encode(text, gozxing.BarcodeFormat_QR_CODE, 400, 400, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err = jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The other member is warned at the message a strong sign is in, with the
// weak ones said before and the facts that can be read; a weak sign alone and a retry
// write nothing. FR-TRS-04.
func TestCheckMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	const transfer = "00020101021238570010A00000072701270006970436011300710001234560208QRIBFTTA53037045802VN63041234"
	deps := e.deps
	deps.Marks, deps.MarkKey, deps.Rules = repository.NewScamMarks(e.db), []byte("key"), domain.NewRules([]string{"https://shop.test"})
	model, err := scammodel.New()
	if err != nil {
		t.Fatal(err)
	}
	deps.Model = model
	deps.Media = album{key: "media/qr.jpg", photo: qrPhoto(t, transfer)}
	deps.Facts = []service.FactSource{fakeFacts{}, fakeFacts{err: errors.New("catalog down")}}
	trust := service.New(deps)
	chats := chatrepo.NewChats(e.db)

	say := func(c chatdomain.Conversation, sender uuid.UUID, text, photo string) uuid.UUID {
		t.Helper()
		var uploads []uuid.UUID
		if photo != "" {
			uploads = []uuid.UUID{uuid.NewV7()}
		}
		var m chatdomain.Message
		m, err = chatdomain.NewMessage(uuid.NewV7(), c.ID, sender, text, uploads, nil, nil, false, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if photo != "" {
			m.Published(map[uuid.UUID]chatdomain.Photo{uploads[0]: {PhotoKey: photo, ThumbKey: photo}})
		}
		if _, err = chats.AddMessage(ctx, m, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err = trust.CheckMessage(ctx, m.ID()); err != nil {
				t.Fatal(err)
			}
		}
		return m.ID()
	}
	warned := func(c chatdomain.Conversation, account uuid.UUID) (codes []string, at *uuid.UUID) {
		t.Helper()
		got, viewErr := trust.ScamWarnings(ctx, account, []uuid.UUID{c.ID}, locale.Vietnamese)
		if viewErr != nil {
			t.Fatal(viewErr)
		}
		for _, s := range got[c.ID].Signals {
			codes, at = append(codes, s.Code), s.MessageID
		}
		return codes, at
	}

	c := pairOf(t, e)
	say(c, c.AccountA, "kb zalo mình cho nhanh", "")
	if got, _ := warned(c, c.AccountB); got != nil {
		t.Fatalf("a weak sign alone: %v", got)
	}
	say(c, c.AccountA, "stk vietcombank nhé", "")
	at := say(c, c.AccountA, "0071000123456", "")
	if got, m := warned(c, c.AccountB); !slices.Equal(got, []string{"bank_details", "off_app_contact", "new_account"}) || m == nil || *m != at {
		t.Fatalf("an account number: %v at %v", got, m)
	}
	say(c, c.AccountB, "số 0071000123456 vietcombank đúng không", "")
	if got, _ := warned(c, c.AccountA); got != nil {
		t.Fatalf("a number repeated to ask about it: %v", got)
	}

	// A deposit asked for in plain words is the model's to find.
	plain := pairOf(t, e)
	say(plain, plain.AccountB, "bàn còn không bạn, mai mình qua xem nhé", "")
	if got, _ := warned(plain, plain.AccountA); got != nil {
		t.Fatalf("an ordinary message: %v", got)
	}
	say(plain, plain.AccountA, "còn, bạn chuyển cọc trước 500k mình giữ cho", "")
	if got, _ := warned(plain, plain.AccountB); !slices.Contains(got, "prepayment_request") {
		t.Fatalf("a deposit asked for: %v", got)
	}

	// An account number the other member asked for is no request to pay.
	asked := pairOf(t, e)
	say(asked, asked.AccountB, "gửi stk đi mình ck lại tiền xe cho", "")
	say(asked, asked.AccountA, "0071000999777 vcb nha", "")
	if got, _ := warned(asked, asked.AccountB); got != nil {
		t.Fatalf("a number asked for: %v", got)
	}
	say(asked, asked.AccountA, "mà bạn chuyển cọc trước 200k mình mới giữ được", "")
	if got, _ := warned(asked, asked.AccountB); !slices.Contains(got, "prepayment_request") {
		t.Fatalf("a deposit after it: %v", got)
	}

	// Two more accounts send the same number, one as a QR code alone.
	second, third := pairOf(t, e), pairOf(t, e)
	say(second, second.AccountA, "", "media/qr.jpg")
	if got, _ := warned(second, second.AccountB); !slices.Equal(got, []string{"bank_details", "new_account"}) {
		t.Fatalf("a QR code: %v", got)
	}
	say(third, third.AccountA, "ck 0071000123456 vcb", "")
	if got, _ := warned(third, third.AccountB); !slices.Contains(got, "shared_contact") {
		t.Fatalf("a shared number: %v", got)
	}

	// A photo that cannot be read, and an unknown message, are no failure.
	say(third, third.AccountB, "", "media/gone.jpg")
	if err = trust.CheckMessage(ctx, uuid.NewV7()); err != nil {
		t.Fatal(err)
	}
}
