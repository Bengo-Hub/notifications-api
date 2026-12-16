# WhatsApp inbox: device copy and Google Drive backup

Added December 2026. On 2026-12-15 I chose this in place of a monthly archive by email. Staff can
keep the inbox on their device, and each business can store its messages in its own Google Drive.
Deleting old messages from our servers comes last and is switched off.

## Copy on the staff device

- Each person switches on "Keep messages on this device" under the conversation list. It is off by
  default, on every device, because customer messages should not stay on a shared computer unless
  someone chose that.
- The copy is an IndexedDB database in the browser, one per business and person
  (`notifications-ui/src/lib/inbox-device-store.ts`).
- The device catches up through `GET /api/v1/whatsapp/conversations/sync?after=&limit=`. It returns
  every message of the business after the cursor, oldest first. The cursor holds the time and the
  id, so it stays valid when the message itself is deleted later. It needs the same permission as
  reading the inbox.
- The feed holds back messages from the last 10 seconds, because a message can be committed slightly
  after a newer one. The open conversation shows new messages at once from its own request.
- Live inbox events start the catch-up. Nothing polls.
- Without a connection, the conversation list and the threads are read from the copy. Where the
  server has no older messages, a thread goes on from the copy.
- Delivery ticks in the copy are the ones from the last time the message was loaded.

The copy is removed when:

- the person switches it off, or signs out;
- another person opens the inbox on the same device;
- the server answers that the person may no longer read the inbox.

A platform owner looking at another business never stores that business's messages.

A browser may clear its storage when the disk is nearly full. Safari clears a site's storage after
7 days of browser use without a visit, unless the app is installed on the home screen. While the
server holds the messages, the next catch-up brings everything back.

## Backup to the business's Google Drive

One Drive per business, connected by its owner or an admin at `/whatsapp/backup` in
notifications-ui. Other staff cannot connect one, so customer messages never go to a cashier's own
Drive. A platform owner cannot connect one for another business.

Code: `internal/modules/whatsappinbox/archive*.go` (the job), `drive_backup.go` (the connection),
`internal/providers/gdrive` (Google), wired in `cmd/worker/inbox_archive.go`.

- Permission asked at Google: `drive.file`. We see only the files we created. Google lists it as
  non-sensitive. The files go to a normal folder, "Codevertex WhatsApp inbox backup".
- The worker looks once a day, fleet-wide. Every month that has ended and is not in the Drive yet is
  stored, oldest first, so a business that connects today also gets its older months.
- One zip per month (`whatsapp-inbox-2026-11.zip`) with a README and one folder per customer:
  `messages.csv` for a spreadsheet and `messages.json`. Cells that start with `=`, `+`, `-` or `@`
  get a leading apostrophe so a spreadsheet never runs a customer's text as a formula. A month above
  20 MiB is split into parts, at most 20.
- Media files are not stored by the inbox, so the backup lists them by type only.
- A file counts as stored only when Google reports the same size and checksum back. A file is never
  replaced. A run that is repeated after a failure can leave two files for one month, and both are
  safe to keep.
- Each file is tried 3 times with exponential backoff (5 s base, 1 min cap) and jitter. A removed
  Google access is not retried; the page then asks the owner to connect again.
- A folder in the Drive's bin is not used, because Google deletes it later. A new one is made.
- The Google token is stored encrypted in `provider_settings` (`inbox_backup` / `google_drive`).
  Without an encryption key nothing can be connected.
- Disconnecting deletes the token and ends the access at Google. The files stay in the Drive.

### Setting it up

A platform owner enters the Google client on the notifications app under Platform > Providers >
Google Drive (client ID, client secret, redirect address). The secret is stored encrypted and the
change works at once, without a restart. The optional environment variables
`GOOGLE_DRIVE_CLIENT_ID` and `GOOGLE_DRIVE_CLIENT_SECRET` are used only while nothing is saved there.
Without either, the backup is off and the inbox does not show it.

Google Cloud project "Codevertex Accounts" (set up on 16 December 2026):

1. The Google Drive API is enabled.
2. The scope `.../auth/drive.file` is on the Data Access page. The app must stay "In production": in
   "Testing", Google ends each connection after 7 days.
3. The sign-in client (type "Web application") has the redirect address
   `https://notifications.codevertexafrica.com/whatsapp/backup`. The address saved on the providers
   page must be exactly this one.

## Deleting from our servers

Off. With `whatsapp.inbox_archive.enabled` set to `true`, a month's messages are deleted once all its
files are confirmed in the Drive, and only the messages that are in those files. A business without
a connected Drive, or with a failing one, keeps everything. Conversation rows always stay.

Settings (ServiceConfig; the platform row is the default, a tenant row overrides it):

| Key | Default | Meaning |
| --- | --- | --- |
| `whatsapp.inbox_archive.enabled` | `false` | Delete messages once they are in the business's Drive. I switch it on after the clauses below are published. |
| `whatsapp.inbox_archive.retention_months` | `1` | Calendar months kept, the current one included. 1 stores last month from the 1st. Range 1 to 24. |

Messages of the months before the switch are stored again and then deleted on the next daily run.

## Draft legal clauses (not published)

For the SSO Terms of Service and Privacy Policy (auth-api legal documents).

**Terms of Service, WhatsApp inbox:**

> You can connect a Google Drive account to keep a backup of your WhatsApp inbox. After each month
> ends we store that month's messages in your Drive. Once Google confirms the files, we may delete
> those messages from our servers. If no Drive is connected, or a backup fails, we do not delete
> them. The files in your Drive belong to you, and you are responsible for keeping them safe. Staff
> who choose to keep messages on their device hold a copy of your customers' messages there until
> they sign out or switch it off.

**Privacy Policy, retention:**

> We keep the WhatsApp messages between a business and its customers for the business, which is the
> controller of that data. If the business connects its own Google Drive, we store each finished
> month there and then delete those messages from our servers. We keep the conversation record: the
> customer's WhatsApp number and profile name, the time of the last message and a short preview.
> We only see the files we create in that Drive. Photos, documents and voice notes are not stored by
> the inbox.

**Change summary:**

> Businesses can back up their WhatsApp inbox to their own Google Drive. After a confirmed backup we
> keep only the current month's messages on our servers.
