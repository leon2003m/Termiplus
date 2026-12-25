package config

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// HealthcheckIfRequested implements the container healthcheck without a
// shell in the image: when the binary is started with "-healthcheck", it
// requests path on the local listen address and exits 0 on HTTP 200, else 1.
// The start of a failed answer is printed, so it shows in the health log.
// With an empty path it only connects: exit 0 when the port accepts.
func HealthcheckIfRequested(listenAddr, path string) {
	if len(os.Args) < 2 || os.Args[1] != "-healthcheck" {
		return
	}
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
	if path == "" {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 3*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck:", err)
			os.Exit(1)
		}
		conn.Close()
		os.Exit(0)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
	reason, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode, strings.TrimSpace(string(reason)))
		os.Exit(1)
	}
	os.Exit(0)
}
