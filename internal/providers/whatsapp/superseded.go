package whatsapp

// supersededTemplate names the approved template a rewritten one replaces. order lists, for each
// of the old template's {{n}}, the index of the new template's parameter that fills it; nil keeps
// the new order, and an empty slice sends no parameters.
type supersededTemplate struct {
	old   string
	order []int
}

// superseded maps a rewritten template to the approved one it replaces, while Meta reviews the
// rewrite: its sends fall back to the old template (template_fallback_name), so a new wording can
// ship before approval. Drop an entry once its rewrite is approved on every WhatsApp account we send
// from (GET /platform/whatsapp/templates/categories).
//
// The entries of 17 November 2026 are the policy audit's rewrites of approved templates with words
// Meta reads as marketing or a login ("enjoy", "thank you for choosing", "sign in"); same parameters,
// same buttons.
//
// The second round of 17 November 2026 (owner decision) rewrites the buttons Meta may read as an
// invitation: "Leave Feedback" and "Review us on Google" on the order templates, "Visit our
// website" on the enquiry reply and "Top up" on the provider balance alert. The order rewrites
// replace both the approved templates and the first round's names (delivered v5/v6, completed
// v3/v4), which Meta never approved, so they fall back straight to the approved ones.
var superseded = map[string]supersededTemplate{
	"ordering_order_delivered_v7_btn":    {old: "ordering_order_delivered_v3_btn"},
	"ordering_order_delivered_v8_btn":    {old: "ordering_order_delivered_v4_btn"},
	"ordering_order_completed_v5_btn":    {old: "ordering_order_completed_v1_btn"},
	"ordering_order_completed_v6_btn":    {old: "ordering_order_completed_v2_btn"},
	"codevertex_enquiry_received_v2_btn": {old: "codevertex_enquiry_received_v1_btn"},
	"provider_balance_low_v3_btn":        {old: "provider_balance_low_v1_btn"},
	// 11 December 2026: Meta held the badge notice as MARKETING ("Great news", "view and share
	// it"). v2 states the record entry with its date; v1 takes name, learner, badge and course.
	"digitika_badge_awarded_v2_btn": {old: "digitika_badge_awarded_v1_btn", order: []int{0, 1, 2, 3}},
	// 14 December 2026: warmer occasion greetings for every business type; same parameters.
	"occasion_christmas_v3": {old: "occasion_christmas_v2"},
	"occasion_new_year_v3":  {old: "occasion_new_year_v2"},
	// 31 December 2026: New Year in the words of each trade; same parameters as the general one.
	"occasion_retail_new_year_v1": {old: "occasion_new_year_v3"},
	// 1 January 2027 (owner): "a privilege to help carry that love" became a thank-you.
	"occasion_gift_registry_new_year_v2": {old: "occasion_gift_registry_new_year_v1"},
	// 1 January 2027: greetings that also fit businesses without premises; same parameters.
	"occasion_hospitality_new_year_v2": {old: "occasion_new_year_v3"},
	"occasion_business_new_year_v2":    {old: "occasion_new_year_v3"},
	"occasion_new_year_v4":             {old: "occasion_new_year_v3"},
	"occasion_christmas_v4":            {old: "occasion_christmas_v3"},
	"occasion_national_day_v3":         {old: "occasion_national_day_v2"},
	// 1 January 2027: the gift receipt thanks the guest in the owner's name; v1 has no owner.
	"hadia_gift_receipt_v2_btn": {old: "hadia_gift_receipt_v1_btn", order: []int{0, 2, 3, 4, 5, 6}},
	// 28 December 2026: the Forever distributors' new title (occasions.FBOTitle); same parameters.
	"occasion_fbo_new_year_v2":              {old: "occasion_fbo_new_year_v1"},
	"occasion_fbo_christmas_v2":             {old: "occasion_fbo_christmas_v1"},
	"occasion_fbo_easter_v2":                {old: "occasion_fbo_easter_v1"},
	"occasion_fbo_idd_v2":                   {old: "occasion_fbo_idd_v1"},
	"occasion_fbo_labour_day_v2":            {old: "occasion_fbo_labour_day_v1"},
	"occasion_fbo_national_day_v2":          {old: "occasion_fbo_national_day_v1"},
	"occasion_fbo_customer_service_week_v2": {old: "occasion_fbo_customer_service_week_v1"},
	"occasion_fbo_birthday_v2":              {old: "occasion_fbo_birthday_v1"},
	"broadcast_fbo_update_v2":               {old: "broadcast_fbo_update_v1"},
}

// addSupersededFallback sets the fallback for a rewritten template. A fallback the caller set is
// kept, unless it is itself a rewrite still in review: then the approved template the primary
// replaces is the safer fallback (an order's two-button review template falls back to its own
// approved predecessor, with both buttons, rather than to the new one-button template).
func addSupersededFallback(metadata map[string]interface{}) {
	if metadata == nil {
		return
	}
	name, _ := metadata["template_name"].(string)
	s, ok := superseded[name]
	if !ok {
		return
	}
	if fb, _ := metadata["template_fallback_name"].(string); fb != "" {
		if _, inReview := superseded[fb]; !inReview {
			return
		}
		delete(metadata, "template_fallback_button_param")
		delete(metadata, "template_fallback_button_params")
	}
	params := stringSliceParam(metadata["template_params"])
	var fbParams []string
	switch {
	case s.order == nil:
		fbParams = append([]string(nil), params...)
	default:
		fbParams = make([]string, 0, len(s.order))
		for _, i := range s.order {
			if i < len(params) {
				fbParams = append(fbParams, params[i])
			}
		}
	}
	metadata["template_fallback_name"] = s.old
	metadata["template_fallback_params"] = fbParams
	if b, _ := metadata["template_button_param"].(string); b != "" {
		metadata["template_fallback_button_param"] = b
	}
	if bs := stringSliceParam(metadata["template_button_params"]); len(bs) > 0 {
		metadata["template_fallback_button_params"] = append([]string(nil), bs...)
	}
}
