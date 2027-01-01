package credits

// metaCredit is where a message and its delivery log row keep the credit that paid for the send.
// Meta bills delivered messages only and can refuse a message minutes after accepting it, so the
// webhook that reports the refusal needs to know which charge to give back.
const metaCredit = "credit"

// NoteCharge keeps the charge in meta. key is the consume key of the spend.
func NoteCharge(meta map[string]any, service, key string) {
	if meta == nil || service == "" || key == "" {
		return
	}
	meta[metaCredit] = map[string]any{"service": service, "key": key}
}

// ChargeOf reads the charge NoteCharge kept. ok is false for a send nobody was charged for.
func ChargeOf(meta map[string]any) (service, key string, ok bool) {
	note, _ := meta[metaCredit].(map[string]any)
	service, _ = note["service"].(string)
	key, _ = note["key"].(string)
	return service, key, service != "" && key != ""
}
