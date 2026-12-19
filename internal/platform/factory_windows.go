//go:build windows

package platform

import (
	"github.com/rypleshhh/wifi-revive/internal/core"
	"github.com/rypleshhh/wifi-revive/internal/platform/windows"
)

func NewDriver() (core.Driver, error) {
	return windows.NewDriver()
}
