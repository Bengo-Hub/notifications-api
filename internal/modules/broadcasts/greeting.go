package broadcasts

import (
	"regexp"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

// offerWords find a message that sells: a discount, a price, or an invitation to buy.
var offerWords = regexp.MustCompile(`(?i)\b(discounts?|offers?|sales?|promos?|promotions?|vouchers?|coupons?|deals?|cashback|free delivery|half price|(buy|shop|order|book) now|(ksh?s?|kes)\.?\s*\d)|\d\s*%|\d+\s*/=`)

// isGreeting reports whether a broadcast is a plain holiday or birthday greeting. Those need no
// agreement to marketing, only that the person never turned messages off (owner, 1 January 2027).
// A greeting that also sells is marketing under Kenya's Data Protection (General) Regulations,
// 2021, regulation 14(2)(c), so it goes only to people who agreed to offers.
func isGreeting(b *ent.Broadcast) bool {
	return b.Kind == entbroadcast.KindGreeting && !sells(b.Content)
}

// sells looks for an offer in every text of a broadcast's content. Template names are not text.
func sells(v any) bool {
	switch t := v.(type) {
	case string:
		return offerWords.MatchString(t)
	case []any:
		for _, x := range t {
			if sells(x) {
				return true
			}
		}
	case map[string]any:
		for k, x := range t {
			if k != "template" && sells(x) {
				return true
			}
		}
	}
	return false
}
