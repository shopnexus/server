package domain

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"

	"golang.org/x/text/unicode/norm"
)

// maxAskedKm is the longest distance read from a query; a larger number of
// kilometres is more likely an odometer or a battery range.
const maxAskedKm = 50

// beyondWeight sinks what is closer than the person asked for under
// whatever else a listing scores.
const beyondWeight = -6

// distanceChip is the chip a distance in the words shows and is turned off by.
const distanceChip = string(AttrNearMe) + "-0"

var (
	askedKm = regexp.MustCompile(`(?i)(?:^|\s)(?:(?:cách|cach)\s+(?:(?:tôi|toi|mình|minh|đây|day|nhà|nha)\s+)?)?` +
		`(?:(dưới|duoi|trong vòng|trong vong|trong bán kính|trong ban kinh|bán kính|ban kinh|trong|không quá|khong qua|tối đa|toi da|<=?|within|under)` +
		`|(trên|tren|xa hơn|xa hon|hơn|hon|ngoài|ngoai|>=?|over))` +
		`\s*(\d{1,3}(?:[.,]\d)?)\s*(?:km|cây số|cay so)(?:\s|$)`)
	// travelled are the words before a distance the item covers, not one
	// between two people.
	travelled = regexp.MustCompile(`(?i)(?:^|\s)(?:đi|di|chạy|chay|odo|lăn bánh|lan banh)(?:\s+(?:được|duoc))?$`)
)

// Distance is how far from them a person asked for, in km; 0 is not asked.
type Distance struct{ Within, Beyond int }

// CutDistance reads "dưới 2km" or "trên 10km" out of q, and returns q
// without those words.
func CutDistance(q string) (string, Distance) {
	s := norm.NFC.String(q)
	m := askedKm.FindStringSubmatchIndex(s)
	if len(m) == 0 || travelled.MatchString(strings.TrimSpace(s[:m[0]])) {
		return q, Distance{}
	}
	km, err := strconv.ParseFloat(strings.Replace(s[m[6]:m[7]], ",", ".", 1), 64)
	rest := strings.Join(strings.Fields(s[:m[0]]+" "+s[m[1]:]), " ")
	if err != nil || km <= 0 || km > maxAskedKm || rest == "" {
		return q, Distance{}
	}
	if m[2] >= 0 {
		return rest, Distance{Within: int(math.Ceil(km))}
	}
	return rest, Distance{Beyond: int(math.Ceil(km))}
}

// Asked reports whether d holds for a search from origin with the chips in
// off turned off.
func (d Distance) Asked(origin *catalogdomain.Point, off []string) bool {
	return d != (Distance{}) && origin != nil && !slices.Contains(off, distanceChip)
}

// Boosts sink the listings closer than d.Beyond.
func (d Distance) Boosts(origin catalogdomain.Point) []catalogdomain.Boost {
	if d.Beyond == 0 {
		return nil
	}
	return []catalogdomain.Boost{{Kind: catalogdomain.BoostNear, Near: origin, RadiusKm: float64(d.Beyond), Weight: beyondWeight}}
}

// Chip shows d in place of a "near me" chip.
func (d Distance) Chip() Chip {
	label := "≤ " + strconv.Itoa(d.Within) + " km"
	if d.Beyond > 0 {
		label = "> " + strconv.Itoa(d.Beyond) + " km"
	}
	return Chip{ID: distanceChip, Kind: AttrNearMe, Label: label}
}
