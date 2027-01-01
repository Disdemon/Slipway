package mesh

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/Disdemon/DokForge/internal/fileutil"
)

// LoadOrCreateKey loads the node's WireGuard private key, or makes one. The
// file is readable only by its owner; the private key never leaves it.
func LoadOrCreateKey(path string) (wgtypes.Key, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		key, err := wgtypes.ParseKey(strings.TrimSpace(string(raw)))
		if err != nil {
			return key, fmt.Errorf("mesh key %s: %w", path, err)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return wgtypes.Key{}, err
	}
	key, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return key, err
	}
	if err := fileutil.WriteAtomic(path, []byte(key.String()+"\n"), 0o600); err != nil {
		return key, err
	}
	return key, nil
}
