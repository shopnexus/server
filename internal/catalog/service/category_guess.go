package service

import (
	"context"
	"fmt"
	"time"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/locale"
)

// guessBatch is how many category texts go in one embedding call.
const guessBatch = 64

// PrepareGuesses waits prepareRetry after its first failure, doubling up to
// prepareRetryMax.
const (
	prepareRetry    = 2 * time.Second
	prepareRetryMax = time.Minute
)

// GuessCategory is UC-LST-01, step 2 and A1: it embeds the listing's text
// with the text model and takes the nearest category text's subcategory.
func (c *Catalog) GuessCategory(ctx context.Context, title, description string) (string, error) {
	text := domain.GuessText(title, description)
	if text == "" || c.d.Text == nil {
		return "", nil
	}
	protos, err := c.prototypes(ctx)
	if err != nil {
		return "", err
	}
	vs, err := c.d.Text.Embed(ctx, []string{text})
	if err != nil {
		return "", fmt.Errorf("embed the listing's text: %w", err)
	}
	return domain.GuessCategory(vs[0], protos), nil
}

// PrepareGuesses embeds the category texts before anyone asks for a guess,
// trying again after a failure until ctx ends. Without it the first seller
// after a start waits for all of them.
func (c *Catalog) PrepareGuesses(ctx context.Context) {
	if c.d.Text == nil {
		return
	}
	for wait := prepareRetry; ; wait = min(2*wait, prepareRetryMax) {
		_, err := c.prototypes(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		c.d.Log.WarnContext(ctx, "the category texts are not embedded yet", "err", err)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

// prototypes embeds the category texts once per process. A failure keeps
// the batches already embedded, and the next call goes on from there.
func (c *Catalog) prototypes(ctx context.Context) ([]domain.CategoryPrototype, error) {
	select {
	case c.protoLock <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the category texts: %w", ctx.Err())
	}
	defer func() { <-c.protoLock }()
	if c.protosReady {
		return c.protos, nil
	}
	tree, err := c.d.Categories.Tree(ctx, locale.Vietnamese)
	if err != nil {
		return nil, fmt.Errorf("read categories: %w", err)
	}
	texts, codes := domain.GuessTexts(tree)
	for len(c.protos) < len(texts) {
		from := len(c.protos)
		vs, embedErr := c.d.Text.Embed(ctx, texts[from:min(from+guessBatch, len(texts))])
		if embedErr != nil {
			return nil, fmt.Errorf("embed the category texts: %w", embedErr)
		}
		for j, v := range vs {
			c.protos = append(c.protos, domain.CategoryPrototype{Code: codes[from+j], Vector: v})
		}
	}
	c.protosReady = true
	return c.protos, nil
}
