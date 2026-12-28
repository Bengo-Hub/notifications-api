# WhatsApp parts of MarketFlow's assistant

MarketFlow's marketing assistant answers business owners on the platform's WhatsApp number.
marketflow-api decides who the sender is and what happens (`internal/worker/whatsapp_assistant.go`
there), marketflow-ai holds the conversation, and this service receives and sends the messages.
Chats with a business's customers on its own or the shared number are a different flow: see "Who
answers" in `integrations.md`.

## In

- `POST /api/v1/webhooks/whatsapp/meta` reads text, template quick replies, reply buttons and list
  rows (`internal/http/handlers/webhooks.go`). STOP is handled first and never reaches the assistant.
- A message on the platform's number is published as `notifications.whatsapp.inbound`
  (`webhooks_assistant.go`, payload in `event-catalog.md`). A tapped button or row carries its id in
  `reply_id`, so the tap is handled by what it means and not by its title. Media without text is not
  published.

## Out

Free-form messages, which Meta accepts only within 24 hours of the person's last message. The
metadata keys are listed at the top of `internal/providers/whatsapp/interactive.go`:

- up to 3 reply buttons (`interactive_buttons`);
- a list of up to 10 rows (`interactive_list_rows`);
- an image or video by link (`media_type`, `media_link`), which Meta fetches itself;
- `fallback_text`, the plain text sent when Meta refuses the interactive message.

Outside the 24 hours only templates go out. The `mf_*` templates and the rule that a link is always a
button are in `whatsapp-template-policy.md`. Messages from the platform's number use
`senderScope: platform` and cost the business no WhatsApp credits.

## Webhook signature

Every delivery is checked against Meta's `X-Hub-Signature-256` with the app secret
(`internal/http/handlers/webhooks_signature.go`). A missing or wrong signature gets 401.

- The secret is `app_secret` in the platform's WhatsApp, Meta Cloud provider settings, else the
  environment variable `WHATSAPP_APP_SECRET`.
- With no secret at all, deliveries are accepted with a warning at most every 10 minutes.
  `WHATSAPP_WEBHOOK_REQUIRE_SIGNATURE=true` rejects them instead. Production has the secret saved, so
  the check is on there; the strict setting is not set yet.
