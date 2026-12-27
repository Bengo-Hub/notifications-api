# Notifications backlog

## Refund notices (December 2026)

Source: [cash control and commerce backlog](https://github.com/Bengo-Hub/codevertex-private-docs/blob/main/shared-docs-internal/backlog/2026-12-cash-control-commerce-backlog.md) (private), raised from a client proposal in December 2026. Item numbers (C1, C2 ...) match that doc.

- [x] C38: When treasury approves a refund, send the refund notice to a tenant-configured recipient list (email, WhatsApp, in-app), replacing manual group messages. Template inherited from the platform default, tenant override allowed. Done 2026-12-12: the treasury consumer handles `treasury.refund.notice_requested` (`cmd/worker/treasury_refund_notice.go`). It reads `recipients[]` (name, email, phone), `channels[]` (email and SMS when empty), `title`, `message`, `details` and `refund_id`. Delivery uses the `shared/generic_notification` template, through the preference gate, at most 20 recipients per event, with one idempotency key per refund and recipient. The recipient list and channels live in treasury's `cash_control.refunds` setting.
- [x] C38 follow-up: push delivery. Done 2026-12-27: with `push` in `channels[]`, the notice also goes to the devices of the tenant's user with the recipient's email (`internal/modules/devices`), on the `finance/refund_notice` push template. Someone without an account or a device gets the other channels only. Treasury must accept `push` in its `cash_control.refunds` setting before anyone can pick it.
