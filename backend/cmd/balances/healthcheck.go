package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

// defaultPort mirrors config.Config.Port's envDefault. The healthcheck can't
// call config.Load: a probe must not fail on config it doesn't use (a pre-rename
// name in the environment is the server's refusal to report, not the probe's).
// TestHealthcheckDefaultPortMatchesConfig pins the two.
const defaultPort = "16710"

// healthcheckCmd is the image's HEALTHCHECK (#1013). The runtime image is
// distroless (no shell, no curl), so the binary probes itself. /healthz runs
// no SQL (ADR-0060 R4): it checks that the path still names the file the
// process opened, so a deleted or replaced database turns the container
// unhealthy.
func healthcheckCmd() error {
	port := os.Getenv("BALANCES_PORT")
	if port == "" {
		port = defaultPort
	}
	return probeHealthz("http://127.0.0.1:"+port+"/healthz", 2*time.Second)
}

func probeHealthz(url string, timeout time.Duration) error {
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
