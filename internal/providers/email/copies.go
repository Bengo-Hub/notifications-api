package email

import (
	"context"
	"errors"
	"net"
	"net/textproto"
)

type refusedCopyKey struct{}

// WithRefusedCopy names a function that hears about each hidden copy (Bcc) the mail server turned
// down. The mail itself still goes to the people it is for: until 31 December 2026 one refused copy
// cancelled the whole message.
func WithRefusedCopy(ctx context.Context, heard func(addr string, err error)) context.Context {
	if heard == nil {
		return ctx
	}
	return context.WithValue(ctx, refusedCopyKey{}, heard)
}

func reportRefusedCopy(ctx context.Context, addr string, err error) {
	if heard, ok := ctx.Value(refusedCopyKey{}).(func(string, error)); ok {
		heard(addr, err)
	}
}

// copyRefused reports an answer about one address only. A 421 means the server is closing the
// connection, and any other kind of error means the connection is gone, so nothing more can be sent.
func copyRefused(err error) bool {
	var reply *textproto.Error
	return errors.As(err, &reply) && reply.Code != 421
}

// TryLater reports a failure that can pass by itself, with nothing sent: the mail server answered
// with a temporary refusal (4yz, RFC 5321 section 4.2.1), or no connection could be made. A final
// refusal (5yz), such as an unknown mailbox or a block for unusual sending, is never one.
func TryLater(err error) bool {
	var reply *textproto.Error
	if errors.As(err, &reply) {
		return reply.Code >= 400 && reply.Code < 500
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
