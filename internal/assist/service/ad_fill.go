package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/shopnexus/server/internal/assist/domain"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/provider/chotot"
	"github.com/shopnexus/server/internal/provider/llm"
)

// FillAd is UC-LST-04, step 5: it writes the draft of a seller's Chợ Tốt
// listing, with the condition the listing states and the category's specs
// it tells. It keeps no read and relays nothing.
func (a *Assist) FillAd(ctx context.Context, ad chotot.Ad) (AdFill, error) {
	started := time.Now()
	// Catalog guesses the category from the listing first, so the model
	// gets the category's specs to fill.
	var cat catalogdomain.Category
	if code := a.d.guessCategory(ctx, uuid.UUID{}, ad.Subject, ad.Body); code != "" {
		cats, err := a.d.Catalog.Categories(ctx, locale.Vietnamese)
		if err != nil {
			return AdFill{}, fmt.Errorf("read the categories: %w", err)
		}
		if i := slices.IndexFunc(cats, func(c catalogdomain.Category) bool { return c.Code == code }); i >= 0 {
			cat = cats[i]
		}
	}
	modelCtx, cancel := context.WithTimeout(ctx, a.d.CallTimeout)
	defer cancel()
	raw, err := a.d.Model.Stream(modelCtx, llm.Request{
		System: adSystemPrompt, User: adUserPrompt(ad, cat), SchemaName: domain.ReplySchemaName,
		Schema: domain.AdReplySchema(cat.Specs),
	}, func(string) {})
	if err != nil {
		return AdFill{}, fmt.Errorf("ask the model: %w", err)
	}
	rep, err := domain.ParseAdReply(raw)
	if err != nil {
		return AdFill{}, fmt.Errorf("read the model's answer: %w", err)
	}
	d, removed, err := domain.AdDraft(rep, ad.Price, cat.Specs)
	if noItem, ok := errors.AsType[domain.NoItemError](err); ok {
		a.d.Log.InfoContext(ctx, "ad fill found no item", "list_id", ad.ListID, "chotot_category", ad.CategoryName)
		return AdFill{NoItem: noItem.Reason, Guessed: []string{}}, nil
	}
	if err != nil {
		return AdFill{}, fmt.Errorf("clean the answer: %w", err)
	}
	d.CategoryCode = cat.Code
	fields := make([]catalogdomain.Spec, len(ad.Params))
	for i, p := range ad.Params {
		fields[i] = catalogdomain.Spec{Label: p.Label, Value: p.Value}
	}
	guessed := []string{}
	if c, ok := domain.AdCondition(fields); ok {
		d.Condition = c
	} else {
		guessed = append(guessed, "condition")
	}
	// No word of the seller's: no subject, body, title or description.
	a.d.Log.InfoContext(ctx, "ad filled", "prompt_version", AdPromptVersion, "list_id", ad.ListID,
		"body_chars", utf8.RuneCountInString(ad.Body), "chotot_category", ad.CategoryName, "category", d.CategoryCode,
		"specs", len(d.Specs), "of_specs", len(cat.Specs), "guessed", guessed, "contact_removed", removed,
		"ms", time.Since(started).Milliseconds())
	return AdFill{Draft: d, ContactRemoved: removed, Guessed: guessed}, nil
}
