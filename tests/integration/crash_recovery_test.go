//go:build integration

package integration

import "testing"

// The executable chaos assertion is load/chaos.ps1 and is run in CI with the
// compose worker. This tagged test keeps the integration suite discoverable
// without requiring Docker in ordinary `go test ./...` runs.
func TestCrashRecoveryContract(t *testing.T) {
	t.Skip("requires docker compose; run: powershell -File load/chaos.ps1")
}
