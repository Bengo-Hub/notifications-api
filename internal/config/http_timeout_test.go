package config

import (
	"os"
	"testing"
	"time"

	"github.com/kelseyhightower/envconfig"
)

// The ingress waits 60s for an answer. A shorter server write timeout drops the answer of a slow
// call that succeeded (linking a WhatsApp number took 23s), and the browser gets a 502.
func TestHTTPWriteTimeoutOutlastsIngress(t *testing.T) {
	t.Setenv("HTTP_WRITE_TIMEOUT", "") // restores the variable after the test
	os.Unsetenv("HTTP_WRITE_TIMEOUT")
	var c HTTPConfig
	if err := envconfig.Process("test_unset", &c); err != nil {
		t.Fatal(err)
	}
	if c.WriteTimeout <= 60*time.Second {
		t.Fatalf("write timeout %s must be longer than the ingress 60s", c.WriteTimeout)
	}
}
