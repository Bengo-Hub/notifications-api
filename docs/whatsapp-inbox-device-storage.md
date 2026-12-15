# WhatsApp inbox: messages kept on the staff device

Added December 2026. I chose this direction on 2026-12-15 in place of the monthly email archive
(`whatsapp-inbox-archive.md`), which stays switched off. It follows the WhatsApp model: the
messages live on the device and a backup goes to the person's own Google Drive.

## Order of work

1. A copy of the inbox on the staff device. Done.
2. A backup of that copy to the person's Google Drive. Open.
3. Deleting old messages from our servers. Off until steps 1 and 2 are in use and the new Terms and
   Privacy clauses are published.

The server keeps every message until step 3. A business shares one inbox between several staff, and
messages also arrive when nobody has the inbox open, so a device can only take over once it holds a
complete copy and a backup exists.

## How the copy works

- Each person switches on "Keep messages on this device" under the conversation list. It is off by
  default, on every device, because customer messages should not stay on a shared computer unless
  someone chose that.
- The copy is an IndexedDB database in the browser, one per business and person
  (`notifications-ui/src/lib/inbox-device-store.ts`).
- The device catches up through `GET /api/v1/whatsapp/conversations/sync?after=&limit=`.
  It returns every message of the business after the cursor, oldest first. The cursor holds the time
  and the id, so it stays valid when the message itself is deleted later.
- The feed holds back messages from the last 10 seconds, because a message can be committed slightly
  after a newer one. The open conversation shows new messages at once from its own request.
- Live inbox events start the catch-up. Nothing polls.
- Without a connection, the conversation list and the threads are read from the copy. Where the
  server has no older messages, a thread goes on from the copy.
- Delivery ticks in the copy are the ones from the last time the message was loaded.

## When the copy is removed

- The person switches it off, or signs out.
- Another person opens the inbox on the same device.
- The server answers that the person may no longer read the inbox.
- A platform owner looking at another business never stores that business's messages.

A browser may clear its storage when the disk is nearly full. Safari clears a site's storage after
7 days of browser use without a visit, unless the app is installed on the home screen. While the
server holds the messages, the next catch-up brings everything back.

## Permission

The feed needs the same permission as reading the inbox (`PermWhatsAppInboxRead`).
