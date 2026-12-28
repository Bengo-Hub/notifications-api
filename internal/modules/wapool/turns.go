package wapool

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// People who name nobody go to the businesses that can answer, in turn (owner, 28 December 2026).

const (
	anyoneID = "anyone"
	// pickAnyone is the id of the list row for a person who has nobody in mind.
	pickAnyone = pickPrefix + anyoneID
	// defaultTurnAfter is how many messages without a name a person sends before they are taken to
	// have nobody in mind. The first two are answered with the question who they want.
	defaultTurnAfter = 2
	// turnsKey holds when each business last got somebody this way.
	turnsKey = "wa:pool:turns"
)

// anyoneRow is offered with the question who the person wants, while a business can answer.
var anyoneRow = Business{TenantID: anyoneID, Name: "Anyone available", Detail: "We connect you to someone who can help"}

// wantsAnyone reports whether m goes to the next business in turn. before is how many messages the
// person sent earlier without saying who they want.
func wantsAnyone(cfg Config, ans Answer, m Inbound, before int) bool {
	after := cfg.TurnAfter
	if after <= 0 {
		after = defaultTurnAfter
	}
	return m.ReplyID == pickAnyone || (!ans.Named && (ans.Anyone || before >= after))
}

// takeTurn picks the business for a person who names nobody: of those that can answer, one that
// already knows the person, else the one whose last turn is longest ago. It is uuid.Nil when none
// can answer.
func (a *Asker) takeTurn(ctx context.Context, ready []uuid.UUID, known []Business, m Inbound) (uuid.UUID, error) {
	// A message tried again stays with the business that may already hold part of the chat.
	if id, err := a.Router.turnOf(ctx, m.MessageID); err != nil || id != uuid.Nil {
		return id, err
	}
	order, err := a.Router.byTurn(ctx, ready)
	if err != nil {
		return uuid.Nil, err
	}
	stranger := func(id uuid.UUID) int {
		if slices.ContainsFunc(known, func(b Business) bool { return b.TenantID == id.String() }) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(order, func(x, y uuid.UUID) int { return cmp.Compare(stranger(x), stranger(y)) })
	for _, id := range order {
		if a.CanReply(ctx, id) {
			return id, a.Router.tookTurn(ctx, id, m.MessageID)
		}
	}
	return uuid.Nil, nil
}

// byTurn sorts businesses by their last turn, those that never had one first.
func (r *Router) byTurn(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	members := make([]string, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}
	scores, err := r.rdb.ZMScore(ctx, turnsKey, members...).Result()
	if err != nil {
		return nil, err
	}
	last := make(map[uuid.UUID]float64, len(ids))
	for i, id := range ids {
		last[id] = scores[i]
	}
	out := slices.Clone(ids)
	slices.SortStableFunc(out, func(x, y uuid.UUID) int { return cmp.Compare(last[x], last[y]) })
	return out, nil
}

// tookTurn puts a business at the back of the queue and remembers which message it got.
func (r *Router) tookTurn(ctx context.Context, id uuid.UUID, messageID string) error {
	pipe := r.rdb.TxPipeline()
	pipe.ZAdd(ctx, turnsKey, redis.Z{Score: float64(time.Now().UnixMilli()), Member: id.String()})
	pipe.Set(ctx, turnKey(messageID), id.String(), claimTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// turnOf is the business that was given messageID, uuid.Nil when none was.
func (r *Router) turnOf(ctx context.Context, messageID string) (uuid.UUID, error) {
	raw, err := r.rdb.Get(ctx, turnKey(messageID)).Result()
	if errors.Is(err, redis.Nil) {
		return uuid.Nil, nil
	}
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.Parse(raw)
}

func turnKey(messageID string) string { return "wa:pool:turn:" + messageID }
