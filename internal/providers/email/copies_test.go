package email

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// fakeMailServer speaks just enough SMTP for one message at a time. answers maps an address to the
// line it gives for RCPT TO; every other address is accepted.
func fakeMailServer(t *testing.T, answers map[string]string) (cfg SMTPConfig, got func() (rcpts []string, body string)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var rcpts []string
	var body strings.Builder
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		say := func(s string) { fmt.Fprintf(conn, "%s\r\n", s) }
		say("220 test")
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case inData && line == ".":
				inData = false
				say("250 queued")
			case inData:
				body.WriteString(line + "\n")
			case strings.HasPrefix(line, "EHLO"):
				say("250 test")
			case strings.HasPrefix(line, "RCPT TO:"):
				addr := extractEmail(strings.TrimPrefix(line, "RCPT TO:"))
				if a, refused := answers[addr]; refused {
					say(a)
					continue
				}
				rcpts = append(rcpts, addr)
				say("250 ok")
			case line == "DATA":
				inData = true
				say("354 go on")
			case line == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return SMTPConfig{Host: "127.0.0.1", Port: addr.Port, From: "Test <no-reply@sender.test>"},
		func() ([]string, string) { <-done; return rcpts, body.String() }
}

const tooMany = "452 4.4.5 Rate limit exceeded, try again later."

func TestARefusedHiddenCopyDoesNotStopTheMail(t *testing.T) {
	cfg, got := fakeMailServer(t, map[string]string{"copy@platform.test": tooMany})
	var refused []string
	ctx := WithRefusedCopy(context.Background(), func(addr string, err error) {
		refused = append(refused, addr)
		if !TryLater(err) {
			t.Errorf("reason lost: %v", err)
		}
	})
	err := NewSMTPProvider(cfg).SendEmail(ctx, "", []string{"customer@shop.test"}, nil,
		[]string{"copy@platform.test", "second@platform.test"}, "", "Hello", "<p>Hi</p>", "Hi", nil)
	if err != nil {
		t.Fatalf("the customer's mail was cancelled: %v", err)
	}
	rcpts, body := got()
	if strings.Join(rcpts, ",") != "customer@shop.test,second@platform.test" {
		t.Errorf("recipients %v", rcpts)
	}
	if strings.Join(refused, ",") != "copy@platform.test" {
		t.Errorf("refused copies heard: %v", refused)
	}
	if !strings.Contains(body, "Hi") || strings.Contains(body, "platform.test") {
		t.Errorf("body wrong, or it shows the hidden copy:\n%s", body)
	}
}

func TestARefusedCopyNeedsNoListener(t *testing.T) {
	cfg, got := fakeMailServer(t, map[string]string{"copy@platform.test": "550 5.1.1 no such user"})
	if err := NewSMTPProvider(cfg).SendEmail(context.Background(), "", []string{"customer@shop.test"}, nil,
		[]string{"copy@platform.test"}, "", "Hello", "<p>Hi</p>", "Hi", nil); err != nil {
		t.Fatal(err)
	}
	if rcpts, _ := got(); len(rcpts) != 1 {
		t.Errorf("recipients %v", rcpts)
	}
}

func TestAClosingServerStopsTheMailAtTheCopy(t *testing.T) {
	cfg, _ := fakeMailServer(t, map[string]string{"copy@platform.test": "421 4.3.2 shutting down"})
	err := NewSMTPProvider(cfg).SendEmail(context.Background(), "", []string{"customer@shop.test"}, nil,
		[]string{"copy@platform.test"}, "", "Hello", "<p>Hi</p>", "Hi", nil)
	if err == nil || !TryLater(err) {
		t.Fatalf("want a failure to try again later, got %v", err)
	}
}

func TestTryLater(t *testing.T) {
	send := func(answer string) error {
		cfg, _ := fakeMailServer(t, map[string]string{"customer@shop.test": answer})
		return NewSMTPProvider(cfg).SendEmail(context.Background(), "", []string{"customer@shop.test"}, nil, nil,
			"", "Hello", "<p>Hi</p>", "Hi", nil)
	}
	if err := send(tooMany); !TryLater(err) {
		t.Errorf("a temporary refusal must be tried again: %v", err)
	}
	for _, final := range []string{"550 5.1.1 no such user", "550 5.4.6 Unusual sending activity detected"} {
		if err := send(final); err == nil || TryLater(err) {
			t.Errorf("a final refusal must not be tried again: %v", err)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close() // nobody answers there now
	err = NewSMTPProvider(SMTPConfig{Host: "127.0.0.1", Port: port, From: "a@b.test"}).
		SendEmail(context.Background(), "", []string{"customer@shop.test"}, nil, nil, "", "s", "h", "t", nil)
	if err == nil || !TryLater(err) {
		t.Errorf("a server that is down must be tried again: %v", err)
	}
	for _, other := range []error{nil, errors.New("smtp not configured"), errors.New("452 in some text")} {
		if TryLater(other) {
			t.Errorf("%v is not a temporary refusal", other)
		}
	}
}
