package messaging

import "strings"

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
