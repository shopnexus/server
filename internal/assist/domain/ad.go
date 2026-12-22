package domain

import (
	"encoding/json"
	"strings"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

// conditionLabel is the field a Chợ Tốt listing states its condition in.
const conditionLabel = "tình trạng"

// AdCondition reads a Chợ Tốt listing's condition from its fields; false
// when it states none ShopNexus can tell.
func AdCondition(fields []catalogdomain.Spec) (catalogdomain.Condition, bool) {
	for _, f := range fields {
		if strings.ToLower(strings.TrimSpace(f.Label)) != conditionLabel {
			continue
		}
		v := strings.ToLower(strings.TrimSpace(f.Value))
		switch {
		case strings.Contains(v, "như mới") || strings.Contains(v, "99%"):
			return catalogdomain.ConditionLikeNew, true
		case strings.HasPrefix(v, "mới"):
			return catalogdomain.ConditionNew, true
		case strings.Contains(v, "đã sử dụng") || strings.Contains(v, "cũ"):
			return catalogdomain.ConditionUsed, true
		}
	}
	return "", false
}

// AdReply is the model's answer for a Chợ Tốt listing: a read's reply and
// the value of each of the category's specs by key, "" when the listing
// does not tell it.
type AdReply struct {
	Reply

	Specs map[string]string `json:"specs"`
}

// ParseAdReply reads the model's whole answer for a Chợ Tốt listing.
func ParseAdReply(raw string) (AdReply, error) {
	var r AdReply
	err := parseObject(raw, &r)
	return r, err
}

// AdReplySchema is AdReply's JSON schema for a category with specs: one
// string per spec, named by its key and described by its name. Without
// specs it is ReplySchema.
func AdReplySchema(specs []catalogdomain.CategorySpec) json.RawMessage {
	if len(specs) == 0 {
		return ReplySchema
	}
	return replySchema("", string(SpecsSchema(specs)))
}

// SpecsSchema is the JSON schema of a category's specs: one string each,
// named by its key and described by its name.
func SpecsSchema(specs []catalogdomain.CategorySpec) json.RawMessage {
	keys, props := make([]string, len(specs)), make([]string, len(specs))
	for i, s := range specs {
		keys[i] = jsonString(s.Key)
		props[i] = keys[i] + `:{"type":"string","description":` + jsonString(s.Name) + `}`
	}
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + strings.Join(keys, ",") +
		`],"properties":{` + strings.Join(props, ",") + `}}`)
}

// ParseSpecs reads the model's whole answer in SpecsSchema.
func ParseSpecs(raw string) (map[string]string, error) {
	var v map[string]string
	err := parseObject(raw, &v)
	return v, err
}

// SpecValues are the values the model gave the category's specs, in the
// category's order, squeezed and cut to catalog's length; a key the category
// lacks and an empty value are dropped.
func SpecValues(values map[string]string, specs []catalogdomain.CategorySpec) []catalogdomain.Spec {
	out := []catalogdomain.Spec{}
	for _, s := range specs {
		v := cut(strings.Join(strings.Fields(values[s.Key]), " "), catalogdomain.MaxSpecText)
		if v != "" {
			out = append(out, catalogdomain.Spec{Key: s.Key, Label: s.Name, Value: v})
		}
	}
	return out
}

// jsonString is s as a JSON string; a string always encodes.
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
