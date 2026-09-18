//go:build !linux || (!amd64 && !arm64)

package securityaudit

import (
	"context"
	"fmt"
	"log"
	"runtime"
)

// Start reports the supported platform contract without touching kernel resources.
func Start(_ context.Context, _ Config, _ *log.Logger) (*Runner, error) {
	return nil, fmt.Errorf("security_audit requires Linux 5.10+ with BTF on amd64 or arm64: platform=%s/%s",
		runtime.GOOS, runtime.GOARCH)
}
