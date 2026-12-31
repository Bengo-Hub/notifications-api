package messaging

// Keys a producer sets in Message.Metadata to hear back how the message went
// (notifications.delivery.status names the same three).
const (
	MetaSourceService = "source_service"
	MetaReferenceType = "reference_type"
	MetaReferenceID   = "reference_id"
)

// MetaSentByTenant marks an email the tenant itself writes, such as a payslip: the inbox shows the
// tenant's name as the sender even when the platform's account carries the message.
const MetaSentByTenant = "sent_by_tenant"

// MetaPrivateLetter marks an email between a company and one of its people, such as a payslip. It is
// never copied to the platform's oversight inbox, and it goes to the address HR keeps even when the
// person has not confirmed it on their login yet, like mail to any other contact of the company.
const MetaPrivateLetter = "private_letter"

// Reference is the document a message is about, in the words of the service that sent it.
type Reference struct{ Service, Type, ID string }

// Correlate tags a message with the document it is about. An empty id tags nothing.
func Correlate(meta map[string]any, ref Reference) map[string]any {
	if meta == nil {
		meta = map[string]any{}
	}
	if ref.ID != "" {
		meta[MetaSourceService], meta[MetaReferenceType], meta[MetaReferenceID] = ref.Service, ref.Type, ref.ID
	}
	return meta
}

// ReferenceOf reads the document a message or its delivery log row is about.
func ReferenceOf(meta map[string]any) (Reference, bool) {
	var ref Reference
	ref.Service, _ = meta[MetaSourceService].(string)
	ref.Type, _ = meta[MetaReferenceType].(string)
	ref.ID, _ = meta[MetaReferenceID].(string)
	return ref, ref.Service != "" && ref.Type != "" && ref.ID != ""
}
