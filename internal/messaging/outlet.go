package messaging

import (
	"strings"

	"github.com/google/uuid"
)

// Metadata keys naming the outlet a message is for. A business merged into another sends as an
// outlet of the business it joined, and the worker shows that outlet's brand
// (cmd/worker/outlet_brand.go).
const (
	MetaOutletID   = "outlet_id"
	MetaOutletCode = "outlet_code"
)

// Outlet is the outlet id or code the metadata names, "" when none.
func Outlet(md map[string]any) string {
	for _, k := range []string{MetaOutletID, MetaOutletCode} {
		if v, _ := md[k].(string); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// EventOutlet returns md naming the outlet the event payload is for, so an order or payment at a
// branch is sent as that branch and shows in its message log. Metadata that already names an outlet
// is kept, and a payload without one (or with the nil id) changes nothing.
func EventOutlet(md, payload map[string]any) map[string]any {
	id, _ := payload[MetaOutletID].(string)
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil || parsed == uuid.Nil || Outlet(md) != "" {
		return md
	}
	return PinOutlet(md, parsed.String())
}

// PinOutlet returns a copy of the metadata that names this outlet only: outlet_id becomes it and
// any outlet_code is dropped. An empty outlet leaves the metadata as it was.
func PinOutlet(md map[string]any, outlet string) map[string]any {
	if outlet == "" {
		return md
	}
	out := make(map[string]any, len(md)+1)
	for k, v := range md {
		out[k] = v
	}
	delete(out, MetaOutletCode)
	out[MetaOutletID] = outlet
	return out
}
