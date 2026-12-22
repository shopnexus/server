package service

import "fmt"

// replyRules ends each read's instructions: the JSON reply. what names the
// source, notItem says when nothing in it is one item for sale, and said and
// specs are the rules of the fields only some replies have.
func replyRules(what, said, specs, notItem string) string {
	return fmt.Sprintf(`Reply with one JSON object and nothing else:
- "subject": the kind of item the %[1]s is of, in two to five Vietnamese words, written first, before you decide, as in
"điện thoại Samsung", "laptop", "ốp lưng điện thoại": the item itself, not what its screen shows or where it lies. With no
item, what the %[1]s shows instead.
- "found": true when one item for sale is the %[1]s's subject, even when its brand, model or size cannot be told. Write
about that one item only. false only when %[2]s.
%[3]s- "title" and "description": as above, in Vietnamese; both empty when found is false.
- "condition": from the seller's words only, never from how the item looks: "new" when they say it was never used
(sealed, unopened, bought and not used), "like_new" when they say it was bought recently or barely used, "used"
otherwise, also when they say nothing about it.
%[4]s- "reason": empty when found is true. When found is false, one short sentence to the seller in Vietnamese with
diacritics: what the %[1]s shows instead and what to send, as in "Ảnh chỉ có một người, chưa thấy món đồ để bán. Chụp
riêng món đồ nhé."
Never ask the seller for more details and never refuse for want of them: write from what you have.
`, what, notItem, said, specs)
}

// saidRule is the video reply's extra field: the model writes down what the
// seller said before the title and description, which keeps what only the
// frames show, and the price, out of the description.
const saidRule = "- \"said\": as above; empty when found is false.\n"

// specFacts says what a spec's value looks like and what counts as stated.
const specFacts = `short and in the listing's units, as in "Asus", "27 inch", "165Hz". The exact model the listing
names counts as stating what every unit of that model has, such as an iPhone 11's brand, Apple.`

// specsRule is a read's specs: the category is not known yet, so the model
// fills any key of the list writeListing puts after the prompt.
const specsRule = `- "specs": the item's specs, each by a key from the list below, where the brackets name the kinds of item that have
it. Go through every key the item's kind has and give each one the title or the description you wrote states, also when
the title only names it, as in "Honda Vision 2021": vehicle_model "Vision", registration_year "2021". The value is in
Vietnamese, ` + specFacts + ` Leave out a key they do not state: never guess, never an empty value. Empty when found is false.
`
