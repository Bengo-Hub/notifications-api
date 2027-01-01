package main

import "github.com/bengobox/notifications-api/internal/personname"

// clientName is the customer a message greets, as their order or account names them, or "esteemed
// client" when that field is empty or holds no name ("Walk-in Customer", "Registry owner").
func clientName(v any) string { return personname.Full(waParam(v, "")) }

// hadiaOwnerName is the registry owner's name as a thank-you signs it, "" when only a stand-in
// ("Registry owner") is known.
func hadiaOwnerName(p map[string]any) string {
	if n := clientName(p["owner_name"]); n != personname.Esteemed {
		return n
	}
	return ""
}
