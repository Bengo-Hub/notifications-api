package channelhealth

import "testing"

type call struct {
	channel string
	healthy bool
}

func recorder() (*[]call, Publisher) {
	var got []call
	return &got, func(channel string, healthy bool, _ string) { got = append(got, call{channel, healthy}) }
}

func TestFailureRunReportsOnce(t *testing.T) {
	got, pub := recorder()
	tr := NewTracker(pub)
	for i := 0; i < FailureRun-1; i++ {
		tr.Failed("SMS", "timeout")
	}
	if len(*got) != 0 {
		t.Fatalf("reported before the run was long enough: %v", *got)
	}
	tr.Failed("sms", "timeout")
	tr.Failed("sms", "timeout")
	if len(*got) != 1 || (*got)[0] != (call{"sms", false}) {
		t.Fatalf("want one unhealthy report, got %v", *got)
	}
}

func TestSendResetsTheRun(t *testing.T) {
	got, pub := recorder()
	tr := NewTracker(pub)
	for i := 0; i < FailureRun-1; i++ {
		tr.Failed("sms", "x")
	}
	tr.Sent("sms")
	for i := 0; i < FailureRun-1; i++ {
		tr.Failed("sms", "x")
	}
	if len(*got) != 0 {
		t.Fatalf("a send in between must start the count again: %v", *got)
	}
}

func TestOnlySwitchableChannelsAndTestPasses(t *testing.T) {
	got, pub := recorder()
	tr := NewTracker(pub)
	for i := 0; i < FailureRun*2; i++ {
		tr.Failed("email", "x")
	}
	TestPassed(pub, "whatsapp")
	if len(*got) != 0 {
		t.Fatalf("email and whatsapp have no credits switch here: %v", *got)
	}
	TestPassed(pub, "sms")
	if len(*got) != 1 || !(*got)[0].healthy {
		t.Fatalf("a passing SMS test reports healthy: %v", *got)
	}
	var nilTracker *Tracker
	nilTracker.Failed("sms", "x") // no panic
	TestPassed(nil, "sms")
}
