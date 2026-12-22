package whatsapp

import (
	"os"
	"strconv"
	"strings"
)

// defaultGraphVersion is the oldest Graph API version a Meta call uses when META_GRAPH_API_VERSION
// names none. Keep it in step with the version on Platform > Providers > WhatsApp and with
// marketflow-api's meta.GraphVersion (v27.0 since 2026-11-10; v28.0 was not live on 2026-12-22).
const defaultGraphVersion = "v27.0"

// GraphVersion is the Graph API version for a Meta call. The platform's version (META_GRAPH_API_VERSION,
// else defaultGraphVersion) is the floor: a configured meta_cloud "api_version" newer than it is used,
// an older one is lifted to it. Tenant rows saved at v25.0 kept those tenants two versions behind the
// platform (2026-12-22), and a version Meta retires would break their sends. One rule for sending,
// Embedded Signup and template sync, which used to fall back to v20.0, v21.0 and v25.0 respectively.
func GraphVersion(configured string) string {
	floor := strings.TrimSpace(os.Getenv("META_GRAPH_API_VERSION"))
	if graphMajorMinor(floor) == nil {
		floor = defaultGraphVersion
	}
	v := strings.TrimSpace(configured)
	if graphMajorMinor(v) == nil || olderGraph(v, floor) {
		return floor
	}
	return v
}

// graphMajorMinor reads "v27.0" as [27 0]; nil for anything else.
func graphMajorMinor(v string) []int {
	s, ok := strings.CutPrefix(v, "v")
	if !ok {
		return nil
	}
	parts := strings.Split(s, ".")
	if len(parts) != 2 {
		return nil
	}
	out := make([]int, 2)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out[i] = n
	}
	return out
}

// olderGraph reports whether version a is older than b (both valid).
func olderGraph(a, b string) bool {
	x, y := graphMajorMinor(a), graphMajorMinor(b)
	if x[0] != y[0] {
		return x[0] < y[0]
	}
	return x[1] < y[1]
}
