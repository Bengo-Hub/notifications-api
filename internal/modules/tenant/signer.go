package tenant

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
)

const (
	signerTTL   = 10 * time.Minute
	signerRetry = time.Minute // after auth-api could not be read
)

// personalUseCases are the business types where the business is one person. Their messages carry
// that person's name, since customers know the person and the brand belongs to someone else.
var personalUseCases = map[string]bool{"fbo": true}

// Signer names the sender of a business's messages: the person who runs it for a business that is
// one person (a Forever Business Owner), else the business's own name.
type Signer struct {
	client *ent.Client
	person func(ctx context.Context, tenantID string) (string, error)

	mu    sync.Mutex
	known map[uuid.UUID]signature
}

type signature struct {
	name  string
	until time.Time
}

// NewSigner reads people's names from auth-api, which owns them.
func NewSigner(client *ent.Client, reach *Reach) *Signer {
	return &Signer{client: client, person: reach.Person, known: map[uuid.UUID]signature{}}
}

// Name is how tenantID signs, "" when the business is unknown. A name is kept for a few minutes;
// when auth-api cannot be read the last one known is used, else the business's name.
func (s *Signer) Name(ctx context.Context, tenantID uuid.UUID) string {
	s.mu.Lock()
	last, seen := s.known[tenantID]
	s.mu.Unlock()
	if seen && time.Now().Before(last.until) {
		return last.name
	}
	t, err := s.client.Tenant.Get(ctx, tenantID)
	if err != nil {
		return last.name
	}
	next := signature{name: strings.TrimSpace(t.Name), until: time.Now().Add(signerTTL)}
	if t.UseCase != nil && personalUseCases[strings.ToLower(strings.TrimSpace(*t.UseCase))] {
		switch person, err := s.person(ctx, tenantID.String()); {
		case err != nil:
			log.Printf("  [tenant-signer] name of %s not read from auth-api: %v", tenantID, err)
			next.until = time.Now().Add(signerRetry)
			if last.name != "" {
				next.name = last.name
			}
		case person != "":
			next.name = person
		}
	}
	s.mu.Lock()
	s.known[tenantID] = next
	s.mu.Unlock()
	return next.name
}
