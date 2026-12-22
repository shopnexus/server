package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/assist/domain"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/provider/llm"
)

// guessWait is how long a read waits for its category: the seller is
// watching and can pick it themselves.
const guessWait = 5 * time.Second

// written is what a read's one model call and catalog's guess beside it
// made: the reply, the category and that category's specs.
type written struct {
	Reply    domain.Reply
	Category string
	Specs    []catalogdomain.Spec
}

// writeListing asks the model for a read's reply, up to mediaTries times
// while it finds no item or gives it no title, publishing its text as partial makes it. The model
// fills specs without knowing the category; catalog guesses that from the
// title while the model writes on, and only its specs are kept. schema is
// the reply's for the spec keys.
func (d Deps) writeListing(ctx context.Context, read uuid.UUID, r llm.Request, schema func(keys []string) json.RawMessage,
	partial func(string) domain.Text,
) (written, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cats, err := d.Catalog.Categories(ctx, locale.Vietnamese)
	if err != nil {
		return written{}, fmt.Errorf("read the categories: %w", err)
	}
	keys, lines := specKeys(cats)
	r.System += "\nThe spec keys, as key: name (kinds of item):\n" + lines
	r.SchemaName, r.Schema = domain.ReplySchemaName, schema(keys)

	guess := make(chan string, 1)
	guessing := false
	startGuess := func(subject, title string) {
		guessing = true
		go func() {
			guessCtx, stop := context.WithTimeout(ctx, guessWait)
			defer stop()
			guess <- d.guessCategory(guessCtx, read, subject, title)
		}()
	}
	var rep domain.ListingReply
	found := false
	for range mediaTries {
		raw, askErr := d.writeText(ctx, read, r, func(so string) domain.Text {
			if !guessing {
				if subject, title, ok := domain.WrittenTitle(so); ok {
					startGuess(subject, title)
				}
			}
			return partial(so)
		})
		if askErr != nil {
			return written{}, askErr
		}
		if rep, err = domain.ParseReply(raw); err != nil {
			return written{}, err
		}
		if found = rep.Found && strings.TrimSpace(rep.Title) != ""; found {
			break
		}
	}
	out := written{Reply: rep.Reply, Specs: []catalogdomain.Spec{}}
	if !found {
		return out, nil
	}
	if !guessing {
		startGuess(rep.Subject, rep.Title)
	}
	out.Category = <-guess
	out.Specs = domain.SpecValues(rep.SpecsByKey(), categoryOf(cats, out.Category).Specs)
	return out, nil
}

// guessCategory is the subcategory catalog reads title and description
// as; "" when the guess fails, which leaves the seller to pick.
func (d Deps) guessCategory(ctx context.Context, read uuid.UUID, title, description string) string {
	code, err := d.Catalog.GuessCategory(ctx, title, description)
	if err != nil {
		d.Log.WarnContext(ctx, "the draft goes without a category", "read", read, "err", err)
		return ""
	}
	return code
}

// category is the category under code, named in Vietnamese; the zero
// Category when there is none.
func (d Deps) category(ctx context.Context, code string) (catalogdomain.Category, error) {
	cats, err := d.Catalog.Categories(ctx, locale.Vietnamese)
	if err != nil {
		return catalogdomain.Category{}, fmt.Errorf("read the categories: %w", err)
	}
	return categoryOf(cats, code), nil
}

func categoryOf(cats []catalogdomain.Category, code string) catalogdomain.Category {
	if i := slices.IndexFunc(cats, func(c catalogdomain.Category) bool { return c.Code == code }); i >= 0 {
		return cats[i]
	}
	return catalogdomain.Category{}
}

// specKeys are the keys of every category's specs, once each, and the
// prompt's list of them, "- key: name (kinds of item)". Many names, such as
// "Loại", only tell what they are beside the kinds.
func specKeys(cats []catalogdomain.Category) (keys []string, lines string) {
	names, sizes := map[string]string{}, map[string]int{}
	for _, c := range cats {
		names[c.Code] = c.DisplayName
		if len(c.Specs) > 0 {
			sizes[c.ParentCode]++
		}
	}
	type kinds struct {
		parents []string
		under   map[string][]string
	}
	var order []catalogdomain.CategorySpec
	uses := map[catalogdomain.CategorySpec]*kinds{}
	for _, c := range cats {
		for _, s := range c.Specs {
			k := uses[s]
			if k == nil {
				k = &kinds{under: map[string][]string{}}
				uses[s], order = k, append(order, s)
			}
			if k.under[c.ParentCode] == nil {
				k.parents = append(k.parents, c.ParentCode)
			}
			k.under[c.ParentCode] = append(k.under[c.ParentCode], c.DisplayName)
		}
	}
	var b strings.Builder
	for _, s := range order {
		if !slices.Contains(keys, s.Key) {
			keys = append(keys, s.Key)
		}
		var of []string
		for _, p := range uses[s].parents {
			// A spec every kind in a group has names the group.
			if under := uses[s].under[p]; len(under) == sizes[p] && names[p] != "" {
				of = append(of, names[p])
			} else {
				of = append(of, under...)
			}
		}
		fmt.Fprintf(&b, "- %s: %s (%s)\n", s.Key, s.Name, strings.Join(of, ", "))
	}
	return keys, b.String()
}
