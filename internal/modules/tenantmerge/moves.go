package tenantmerge

import (
	"context"
	"database/sql"
	"fmt"
)

// A move is one table's part of the step. Its queries name their arguments by role, because a
// tenant id is a uuid in most tables and text in provider_settings and delivery_logs.
type move struct {
	table    string
	move     string
	moveArgs []arg
	left     string // counts S's rows the move kept on S; "" when it keeps none
	leftArgs []arg
}

type arg int

const (
	argSource arg = iota
	argTarget
	argSourceText
	argTargetText
	argOutlet
	argSourceSlug
)

func (a arg) value(r Request) any {
	switch a {
	case argSource:
		return r.SourceID
	case argTarget:
		return r.TargetID
	case argSourceText:
		return r.SourceID.String()
	case argTargetText:
		return r.TargetID.String()
	case argOutlet:
		return r.HQOutletID.String()
	default:
		return r.SourceSlug
	}
}

func values(r Request, args []arg) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a.value(r)
	}
	return out
}

// always moves whatever the step's history flag says.
var always = []move{
	{
		// S's own settings become the settings of the outlet S became; a row S had for one of its
		// outlets keeps that outlet (outlets keep their ids).
		table: "provider_settings",
		move: `UPDATE provider_settings p SET tenant_id = $2, outlet_id = CASE WHEN p.outlet_id = '' THEN $3 ELSE p.outlet_id END
			WHERE p.tenant_id IN ($1, $4) AND NOT EXISTS (
				SELECT 1 FROM provider_settings q WHERE q.tenant_id = $2
				AND q.outlet_id = CASE WHEN p.outlet_id = '' THEN $3 ELSE p.outlet_id END
				AND q.environment = p.environment AND q.provider_type IS NOT DISTINCT FROM p.provider_type
				AND q.provider_name IS NOT DISTINCT FROM p.provider_name AND q.key IS NOT DISTINCT FROM p.key)`,
		moveArgs: []arg{argSourceText, argTargetText, argOutlet, argSourceSlug},
		left:     `SELECT count(*) FROM provider_settings WHERE tenant_id IN ($1, $2)`,
		leftArgs: []arg{argSourceText, argSourceSlug},
	},
	{
		// An address that opted out of S keeps its opt-out under T.
		table: "suppressions",
		move: `UPDATE suppressions p SET tenant_id = $2 WHERE p.tenant_id = $1 AND NOT EXISTS (
				SELECT 1 FROM suppressions q WHERE q.tenant_id = $2 AND q.channel = p.channel
				AND q.address_hash = p.address_hash AND q.scope = p.scope)`,
		moveArgs: []arg{argSource, argTarget},
		left:     `SELECT count(*) FROM suppressions WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
	{
		// A user T already has (same email) stays T's; S's copy is left on S.
		table: "users",
		move: `UPDATE users u SET tenant_id = $2, updated_at = now() WHERE u.tenant_id = $1 AND NOT EXISTS (
				SELECT 1 FROM users v WHERE v.tenant_id = $2 AND v.email = u.email)`,
		moveArgs: []arg{argSource, argTarget},
		left:     `SELECT count(*) FROM users WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
	{
		table:    "device_tokens",
		move:     `UPDATE device_tokens SET tenant_id = $2, updated_at = now() WHERE tenant_id = $1`,
		moveArgs: []arg{argSource, argTarget},
	},
}

// withHistory moves only when the step asks for history.
var withHistory = []move{
	{
		// An occasion broadcast T already sent that year stays S's (one per tenant, occasion and year).
		table: "broadcasts",
		move: `UPDATE broadcasts b SET tenant_id = $2, updated_at = now(),
				metadata = coalesce(b.metadata, '{}'::jsonb) || jsonb_build_object('outlet_id', $3::text, 'merged_from', $4::text)
			WHERE b.tenant_id = $1 AND (b.occasion_id IS NULL OR NOT EXISTS (
				SELECT 1 FROM broadcasts c WHERE c.tenant_id = $2 AND c.occasion_id = b.occasion_id AND c.occasion_year = b.occasion_year))`,
		moveArgs: []arg{argSource, argTarget, argOutlet, argSourceText},
		left:     `SELECT count(*) FROM broadcasts WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
	{
		// Recipients follow their broadcast.
		table: "broadcast_recipients",
		move: `UPDATE broadcast_recipients r SET tenant_id = $2 WHERE r.tenant_id = $1
			AND r.broadcast_id IN (SELECT id FROM broadcasts WHERE tenant_id = $2)`,
		moveArgs: []arg{argSource, argTarget},
		left:     `SELECT count(*) FROM broadcast_recipients WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
	{
		table: "delivery_logs",
		move: `UPDATE delivery_logs SET tenant_id = $2,
				metadata = coalesce(metadata, '{}'::jsonb) || jsonb_build_object('outlet_id', $3::text, 'merged_from', $1::text)
			WHERE tenant_id IN ($1, $4)`,
		moveArgs: []arg{argSourceText, argTargetText, argOutlet, argSourceSlug},
	},
	{
		// A conversation T already has with the same customer on the same number stays S's.
		table: "whats_app_conversations",
		move: `UPDATE whats_app_conversations c SET tenant_id = $2, updated_at = now() WHERE c.tenant_id = $1 AND NOT EXISTS (
				SELECT 1 FROM whats_app_conversations d WHERE d.tenant_id = $2
				AND d.phone_number_id = c.phone_number_id AND d.customer_wa_id = c.customer_wa_id)`,
		moveArgs: []arg{argSource, argTarget},
		left:     `SELECT count(*) FROM whats_app_conversations WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
	{
		// Messages follow their conversation.
		table: "whats_app_messages",
		move: `UPDATE whats_app_messages m SET tenant_id = $2 WHERE m.tenant_id = $1
			AND m.conversation_id IN (SELECT id FROM whats_app_conversations WHERE tenant_id = $2)`,
		moveArgs: []arg{argSource, argTarget},
		left:     `SELECT count(*) FROM whats_app_messages WHERE tenant_id = $1`,
		leftArgs: []arg{argSource},
	},
}

func moves(history bool) []move {
	if !history {
		return always
	}
	return append(append([]move{}, always...), withHistory...)
}

// run applies one move and counts what it left on S.
func (m move) run(ctx context.Context, tx *sql.Tx, req Request) (moved, left int, err error) {
	r, err := tx.ExecContext(ctx, m.move, values(req, m.moveArgs)...)
	if err != nil {
		return 0, 0, fmt.Errorf("move %s: %w", m.table, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	if m.left != "" {
		if err := tx.QueryRowContext(ctx, m.left, values(req, m.leftArgs)...).Scan(&left); err != nil {
			return 0, 0, fmt.Errorf("count %s left: %w", m.table, err)
		}
	}
	return int(n), left, nil
}
