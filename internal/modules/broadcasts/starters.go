package broadcasts

import "regexp"

// gapRe matches a starter's fill-in gap such as [date] or [what it is, in one sentence].
var gapRe = regexp.MustCompile(`\[[A-Za-z][^\[\]\n]{0,80}\]`)

// UnfilledGaps lists the starter gaps still in the text of the broadcast's channels, each once.
func UnfilledGaps(c Content, channels []string) []string {
	var texts []string
	for _, ch := range channels {
		switch {
		case ch == "email" && c.Email != nil:
			texts = append(texts, c.Email.Subject, c.Email.Body)
		case ch == "sms" && c.SMS != nil:
			texts = append(texts, c.SMS.Body)
		case ch == "whatsapp" && c.WhatsApp != nil:
			texts = append(texts, c.WhatsApp.Message)
		case ch == "push" && c.Push != nil:
			texts = append(texts, c.Push.Title, c.Push.Body)
		case ch == "in_app" && c.InApp != nil:
			texts = append(texts, c.InApp.Title, c.InApp.Summary)
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range texts {
		for _, g := range gapRe.FindAllString(t, -1) {
			if !seen[g] {
				seen[g] = true
				out = append(out, g)
			}
		}
	}
	return out
}

// Starter is a preloaded marketing message the composer can start from (owner, 13 December 2026:
// a built-in catalogue, the same for every sender). The sender edits it or has AI rewrite it.
// Texts use only the allowed placeholders; {business_name} only suits messages to businesses.
type Starter struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`     // broadcast kind: marketing, announcement, service_notice
	Brief   string `json:"brief"`    // what the AI writer is told the message is about
	ForWhom string `json:"for_whom"` // customers, tenants or any
	Email   struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	} `json:"email"`
	SMS    string `json:"sms"`
	Banner struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"banner"`
}

func starter(key, name, kind, forWhom, brief, subject, body, sms, bannerTitle, bannerSummary string) Starter {
	s := Starter{Key: key, Name: name, Kind: kind, ForWhom: forWhom, Brief: brief, SMS: sms}
	s.Email.Subject, s.Email.Body = subject, body
	s.Banner.Title, s.Banner.Summary = bannerTitle, bannerSummary
	return s
}

// Starters is the catalogue, in the order the picker shows it.
var Starters = []Starter{
	starter("product_launch", "New product or service", "marketing", "any",
		"announce a new product or service and invite people to try it",
		"Something new from {sender_name}",
		"Dear {first_name},\n\nWe have something new for you: [what it is, in one sentence].\n\n[Why it matters to them: the problem it solves or what it makes easier.]\n\n[How to get it: visit, order, book or reply.]\n\nThank you for being with us,\n{sender_name}",
		"{sender_name}: something new is here. [What it is]. [How to get it].",
		"New: [product]", "[One sentence on what it is and why it helps.]"),
	starter("special_offer", "Special offer", "marketing", "any",
		"a limited special offer or discount with its real terms",
		"An offer for you, {first_name}",
		"Dear {first_name},\n\nFor a limited time, [the offer, with the real price or discount].\n\n[What it covers and any conditions.]\n\nThe offer ends on [date]. [How to claim it.]\n\nWarm regards,\n{sender_name}",
		"{sender_name}: [offer] until [date]. [How to claim].",
		"Offer: [headline]", "[The offer and when it ends.]"),
	starter("newsletter", "Monthly news", "marketing", "any",
		"a short monthly update with what is new and what is coming",
		"News from {sender_name} this month",
		"Dear {first_name},\n\nHere is what is new this month:\n\n[Update one]\n\n[Update two]\n\nComing soon: [what is next].\n\nThank you,\n{sender_name}",
		"{sender_name}: [the top update this month]. [Link or how to learn more].",
		"This month at {sender_name}", "[The top update in one sentence.]"),
	starter("event_invite", "Event invitation", "marketing", "any",
		"invite people to an event, webinar or open day, with the date, time and place",
		"You are invited: [event]",
		"Dear {first_name},\n\nWe would love to see you at [event] on [date] at [time], [place or link].\n\n[What will happen and why it is worth coming.]\n\n[How to register or reply.]\n\nSee you there,\n{sender_name}",
		"{sender_name}: join us for [event] on [date], [time]. [How to register].",
		"Join us: [event]", "[Date, time and how to register.]"),
	starter("we_miss_you", "We miss you", "marketing", "customers",
		"win back customers who have not bought or visited for a while, warmly and without pressure",
		"We miss you, {first_name}",
		"Dear {first_name},\n\nIt has been a while, and we miss you.\n\n[What is new since their last visit.]\n\n[An honest reason to come back, or an offer if there is one.]\n\nWe hope to see you soon,\n{sender_name}",
		"{sender_name}: we miss you, {first_name}. [What is new]. [How to come back].",
		"", ""),
	starter("thank_you", "Thank you", "marketing", "any",
		"thank customers for their support, with no selling",
		"Thank you, {first_name}",
		"Dear {first_name},\n\nThank you for choosing {sender_name}. [A sentence about what their support has meant.]\n\n[An optional small next step: follow us, leave a review or tell a friend.]\n\nWith gratitude,\n{sender_name}",
		"{sender_name}: thank you for your support, {first_name}.",
		"Thank you", "[A short thank-you note.]"),
	starter("review_request", "Ask for a review", "marketing", "customers",
		"ask happy customers to leave a review",
		"How did we do, {first_name}?",
		"Dear {first_name},\n\nThank you for choosing {sender_name}. If you were happy with us, a short review would help others find us: [review link].\n\nIf anything was not right, reply to this email and we will put it right.\n\nThank you,\n{sender_name}",
		"{sender_name}: thank you, {first_name}. A quick review helps us a lot: [link].",
		"", ""),
	starter("lead_follow_up", "Follow up a lead", "marketing", "customers",
		"follow up people who asked about a product or service and invite them to take the next step",
		"About your enquiry, {first_name}",
		"Dear {first_name},\n\nThank you for your interest in [product or service].\n\n[One or two sentences answering the usual questions.]\n\n[The next step: book a call, visit, or reply with a convenient time.]\n\nKind regards,\n{sender_name}",
		"{sender_name}: thanks for your interest in [product], {first_name}. [Next step].",
		"", ""),
	starter("feature_update", "New feature for businesses", "announcement", "tenants",
		"tell businesses about a new feature in the system and how it helps them",
		"New in your dashboard: [feature]",
		"Dear {first_name},\n\n[Feature] is now live for {business_name}.\n\n[What it does and how it helps, in two sentences.]\n\n[Where to find it and a link to the guide.]\n\nThank you,\n{sender_name}",
		"{sender_name}: [feature] is now live for {business_name}. [Where to find it].",
		"New: [feature]", "[What it does and where to find it.]"),
	starter("maintenance", "Planned maintenance", "service_notice", "any",
		"a planned maintenance or downtime notice with the window and what is affected",
		"Planned maintenance on [date]",
		"Dear {first_name},\n\nWe will carry out planned maintenance on [date] from [start] to [end].\n\n[What will be unavailable and what keeps working.]\n\nWe are sorry for any inconvenience.\n\n{sender_name}",
		"{sender_name}: planned maintenance on [date], [start] to [end]. [What is affected].",
		"Maintenance on [date]", "[The window and what is affected.]"),
}
