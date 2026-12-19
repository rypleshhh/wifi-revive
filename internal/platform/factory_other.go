//go:build !windows

package platform

import (
	"fmt"
	"runtime"

	"github.com/rypleshhh/wifi-revive/internal/core"
)

func NewDriver() (core.Driver, error) {
	return nil, fmt.Errorf("платформа %s пока не поддерживается", runtime.GOOS)
}
