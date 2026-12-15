# WhatsApp inbox: monthly archive

Added December 2026 (plan item P7). Code: `internal/modules/whatsappinbox/archive*.go`, wired in
`cmd/worker/inbox_archive.go`.

Status: switched off, and the clauses below stay unpublished. On 2026-12-15 I chose to keep messages
on the staff device with a Google Drive backup instead (`whatsapp-inbox-device-storage.md`).

## What it does

On the 1st of each month the worker takes every tenant's WhatsApp inbox messages of the month that
just left the retention window (by default the previous calendar month, Africa/Nairobi time),
zips them and emails the zip to the tenant's owner and admins. Only after the mail provider accepted
every email are those messages hard deleted from our database. Conversation rows stay (name, phone,
last message preview, unread count), and so do all messages of the current month.

The zip holds a `README.txt` and one folder per customer (`<phone>-<name>/`) with:

- `messages.csv`: one message per row (sent_at, direction, from, type, status, message,
  whatsapp_message_id, sent_by_user_id). Cells that start with `=`, `+`, `-` or `@` get a leading
  apostrophe so a spreadsheet never runs a customer's text as a formula.
- `messages.json`: the conversation and the same messages.

Media files are not stored by the inbox, so the archive lists them by type only.

## Safety rules

- Nothing is deleted unless every email of the month was accepted. A failed email, a tenant with no
  admin email, or an archive larger than the allowed number of emails keeps every message.
- Only the messages that were inside the emailed zips are deleted, and the delete repeats the tenant
  and the month in its filter. Deletes run in batches of 500.
- Each email is tried 3 times with exponential backoff (5 s base, 1 min cap) and jitter. No loop
  runs without a bound.
- Size: one email carries at most 5 MiB of zip. A larger month is split into parts
  (`whatsapp-inbox-2026-11-part1-of-3.zip`), first by conversation, then by message. Above 10 parts
  the tenant is reported in the worker log (`inbox archive failed; messages kept`) and nothing is
  sent or deleted. notifications-api has no object storage, so there is no signed link option yet.
- Scheduling: the worker checks hourly and runs once a day fleet-wide (shared `RunOnce`, daily key)
  from the 1st to the 7th of the month, so a worker that was down on the 1st catches up. Each tenant
  runs under its own `RunOnce` key for the month, held 32 days after success, so replicas and later
  days never repeat a finished tenant; a failure frees the key and the next day retries. Re-running
  after success finds no messages and sends nothing.
- Emails go from the platform's email account (Codevertex holds the data and sends the business its
  copy). Recipients come from auth-api's reach list: owner, admin and tenant contact addresses, at
  most 5.

## Settings (ServiceConfig)

Platform row (tenant_id NULL) is the default, a tenant row overrides it, with neither the code
default applies. The seed creates the platform rows only when missing, so a reseed never undoes a
platform admin's choice.

| Key | Default | Meaning |
| --- | --- | --- |
| `whatsapp.inbox_archive.enabled` | `false` | Off until the Terms and Privacy clause below is published (decision 2026-12-15). The platform admin sets it to `true` in platform settings once the clause is live; a tenant row overrides the platform value. |
| `whatsapp.inbox_archive.retention_months` | `1` | Calendar months kept, the current one included. 1 archives last month on the 1st; 2 keeps last month and archives the one before. Range 1 to 24. |

Platform admins set them on the platform settings page (`PUT /api/v1/platform/config/{key}`) or per
tenant (`PUT /api/v1/platform/tenant-config/{tenantId}/{key}`).

## Draft legal clauses (owner step, not published)

These go into the SSO Terms of Service and Privacy Policy (auth-api legal documents) as a new
non-material version with a change summary. I publish them myself; until then they are open.

**Terms of Service, under the WhatsApp inbox or Messaging section:**

> Monthly archive of WhatsApp inbox messages. To keep the data we hold to what the service needs,
> on the first day of each month we send the business's owner and administrators an archive (a zip
> file with a CSV and a JSON file per customer) of the WhatsApp inbox messages from the previous
> month, by email to the addresses on the account. Once the email has been accepted for delivery we
> permanently delete those messages from our servers. Conversations and messages of the current
> month stay in the inbox. The business is responsible for keeping its archive. A platform
> administrator may change how many months are kept or switch the archive off for a business; if
> an archive cannot be sent, no messages are deleted.

**Privacy Policy, under Retention:**

> WhatsApp inbox messages between a business and its customers are kept on our servers for the
> current calendar month. On the first day of each month the previous month's messages are emailed
> to the business that owns them, which is the controller of that data, and then permanently
> deleted from our systems. We keep the conversation record (the customer's WhatsApp number and
> profile name, the time of the last message and a short preview) so the business can continue the
> conversation. Media files sent over WhatsApp are not stored by the inbox.

**Change summary for the version:**

> We now email each business a monthly archive of its WhatsApp inbox messages and delete those
> messages from our servers once the email is accepted. Only the current month's messages stay in
> the inbox.

## Open

- Publish the clauses above in auth-api (owner).
- Subscription catalog feature `whatsapp.inbox_archive` (plan item P8) is not checked by the job
  yet; the job runs for every tenant with inbox messages unless switched off.
- Messages older than the archived month that existed before this job shipped (backlog) are not
  swept: each run archives one month only. Decide whether the first run should take the backlog.
- Over 10 parts there is no signed link fallback because notifications-api has no object storage.
