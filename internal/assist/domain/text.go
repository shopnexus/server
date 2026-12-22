package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"uuid"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

// MaxReason is the longest reason a failed read keeps for the seller.
const MaxReason = 300

// Reply is the model's answer for a read, in the shape ReplySchema asks
// for: what the source shows, whether it is one item for sale, the title,
// description and condition, and, when it is not, why, in a sentence for
// the seller.
type Reply struct {
	Subject     string                  `json:"subject"`
	Found       bool                    `json:"found"`
	Title       string                  `json:"title"`
	Description string                  `json:"description"`
	Condition   catalogdomain.Condition `json:"condition"`
	Reason      string                  `json:"reason"`
}

// ListingReply is a photo's or a video's reply: Reply with the specs the
// model read, of any category.
type ListingReply struct {
	Reply

	Specs []ReadSpec `json:"specs"`
}

// ReadSpec is a spec's value by its key.
type ReadSpec struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SpecsByKey are the reply's spec values; a key given twice keeps its last.
func (r ListingReply) SpecsByKey() map[string]string {
	out := make(map[string]string, len(r.Specs))
	for _, s := range r.Specs {
		out[s.Key] = s.Value
	}
	return out
}

// ReplySchema is Reply's JSON schema. The fields are in the order the model
// writes them, so it names the subject before it decides.
var ReplySchema = replySchema("", "")

// PhotoReplySchema is ReplySchema with specs, each by one of keys.
func PhotoReplySchema(keys []string) json.RawMessage { return replySchema("", listSchema(keys)) }

// VideoReplySchema is PhotoReplySchema with "said" before the title: the
// facts the seller spoke, which the description is written from. Reply
// drops it.
func VideoReplySchema(keys []string) json.RawMessage {
	return replySchema(`"said":{"type":"string"},`, listSchema(keys))
}

// listSchema is a list of specs, each by one of keys.
func listSchema(keys []string) string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = jsonString(k)
	}
	return `{"type":"array","items":{"type":"object","additionalProperties":false,"required":["key","value"],` +
		`"properties":{"key":{"type":"string","enum":[` + strings.Join(quoted, ",") + `]},"value":{"type":"string"}}}}`
}

// replySchema is Reply's JSON schema with said, a property, before the title
// and specs, a property's schema, after the description; "" leaves each out.
func replySchema(said, specs string) json.RawMessage {
	required, props := `"title","description","condition",`, ""
	if said != "" {
		required = `"said",` + required
	}
	required = `"subject","found",` + required
	if specs != "" {
		required, props = required+`"specs",`, `"specs":`+specs+`,`
	}
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + required + `"reason"],` +
		`"properties":{"subject":{"type":"string"},"found":{"type":"boolean"},` + said + `"title":{"type":"string"},` +
		`"description":{"type":"string"},"condition":{"type":"string","enum":["new","like_new","used"]},` + props +
		`"reason":{"type":"string"}}}`)
}

// ReplySchemaName names ReplySchema in the request.
const ReplySchemaName = "listing_read"

// ParseReply reads the model's whole answer. Text or a code fence around
// the object is dropped.
func ParseReply(raw string) (ListingReply, error) {
	var r ListingReply
	err := parseObject(raw, &r)
	return r, err
}

// parseObject decodes the JSON object in raw into out, dropping any text
// or code fence around it.
func parseObject(raw string, out any) error {
	start, end := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}')
	if start < 0 || end < start {
		return fmt.Errorf("%w: no JSON object", ErrBadReply)
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), out); err != nil {
		return fmt.Errorf("%w: %w", ErrBadReply, err)
	}
	return nil
}

// ErrBadReply is an answer that is not the JSON ReplySchema asks for.
var ErrBadReply = errors.New("assist: the model's answer is not the reply's JSON")

// NoItemError is a reply that shows no item for sale, with the model's
// reason; [errors.Is] matches it to ErrNoItem.
type NoItemError struct{ Reason string }

func (NoItemError) Error() string        { return ErrNoItem.Error() }
func (NoItemError) Is(target error) bool { return target == ErrNoItem }

// Text is the title and description the model has written for a read.
type Text struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

// cleanText squeezes the title and cuts it to the listing's, and trims the
// description and cuts it to maxDescription.
func cleanText(title, description string, maxDescription int) Text {
	return Text{
		Title:       cut(strings.Join(strings.Fields(title), " "), catalogdomain.MaxTitle),
		Description: cut(strings.TrimSpace(description), maxDescription),
	}
}

// PartialText is the text of an answer the model is still writing. It is
// empty until the answer says it found an item.
func PartialText(raw string, maxDescription int) Text {
	v := scanPartial(raw)
	if found, ok := v["found"].(bool); !ok || !found {
		return Text{}
	}
	title, ok := v["title"].(string)
	if !ok {
		return Text{}
	}
	description, ok := v["description"].(string)
	if !ok {
		description = ""
	}
	return cleanText(title, description, maxDescription)
}

// WrittenTitle is the subject and title of an answer that found an item,
// once the model has written past them.
func WrittenTitle(raw string) (subject, title string, ok bool) {
	v := scanPartial(raw)
	if found, is := v["found"].(bool); !is || !found {
		return "", "", false
	}
	if _, past := v["description"]; !past {
		return "", "", false
	}
	subject, hasSubject := v["subject"].(string)
	title, hasTitle := v["title"].(string)
	return subject, title, hasSubject && hasTitle && strings.TrimSpace(title) != ""
}

// textDraft is the draft of a whole reply: its title, description and
// condition (used when it names none), with no specs and no photos. A reply that found nothing, or has no
// title, is a NoItemError.
func textDraft(r Reply, maxDescription int) (Draft, error) {
	t := cleanText(r.Title, r.Description, maxDescription)
	if !r.Found || t.Title == "" {
		return Draft{}, NoItemError{Reason: r.Reason}
	}
	condition := r.Condition
	if condition != catalogdomain.ConditionNew && condition != catalogdomain.ConditionLikeNew {
		condition = catalogdomain.ConditionUsed
	}
	return Draft{
		Title: t.Title, Description: t.Description, Condition: condition,
		Specs: []catalogdomain.Spec{}, Photos: []uuid.UUID{},
	}, nil
}

// VideoDraft is the draft of a video read's reply. Its photos are the
// sharpest frame, the cover, then the others in time order, MaxKept in all.
func VideoDraft(r Reply, frames []Photo, sharpest int) (Draft, error) {
	d, err := textDraft(r, catalogdomain.MaxDescription)
	if err != nil {
		return Draft{}, err
	}
	if sharpest >= 0 && sharpest < len(frames) {
		d.Photos = append(d.Photos, frames[sharpest].UploadID)
	}
	for i, f := range frames {
		if i != sharpest && len(d.Photos) < MaxKept {
			d.Photos = append(d.Photos, f.UploadID)
		}
	}
	return d, nil
}

// scanPartial reads the string and boolean values of a JSON object that
// may be cut short; a string cut short is kept as far as it goes.
func scanPartial(raw string) map[string]any {
	out := map[string]any{}
	i := strings.IndexByte(raw, '{')
	if i < 0 {
		return out
	}
	for i++; ; {
		i = skipSpace(raw, i)
		if i < len(raw) && raw[i] == ',' {
			i = skipSpace(raw, i+1)
		}
		if i >= len(raw) || raw[i] != '"' {
			return out
		}
		key, next, closed := readString(raw, i)
		if !closed {
			return out
		}
		i = skipSpace(raw, next)
		if i >= len(raw) || raw[i] != ':' {
			return out
		}
		i = skipSpace(raw, i+1)
		switch {
		case i >= len(raw):
			return out
		case raw[i] == '"':
			s, next, closed := readString(raw, i)
			out[key] = s
			if !closed {
				return out
			}
			i = next
		case strings.HasPrefix(raw[i:], "true"):
			out[key], i = true, i+4
		case strings.HasPrefix(raw[i:], "false"):
			out[key], i = false, i+5
		default:
			return out
		}
	}
}

func skipSpace(s string, i int) int {
	for i < len(s) && strings.IndexByte(" \t\r\n", s[i]) >= 0 {
		i++
	}
	return i
}

// readString decodes the JSON string that starts at s[i], a quote. Cut
// short, it is what decodes so far, and closed is false.
func readString(s string, i int) (v string, next int, closed bool) {
	end := len(s)
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			// An escape cut short is dropped.
			n := 2
			if j+1 < len(s) && s[j+1] == 'u' {
				n = 6
			}
			if j+n > len(s) {
				end = j
			}
			j += n - 1
		case '"':
			_ = json.Unmarshal([]byte(s[i:j+1]), &v)
			return v, j + 1, true
		default:
		}
	}
	_ = json.Unmarshal([]byte(s[i:min(end, len(s))]+`"`), &v)
	return v, len(s), false
}
