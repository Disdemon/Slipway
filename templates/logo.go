package templates

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
)

// MaxLogoSize bounds a template's logo: an index holds them all.
const MaxLogoSize = 24 << 10

// LogoFiles are the names a template folder's logo may have.
var LogoFiles = []string{"logo.svg", "logo.png"}

var logoTypes = map[string]string{".svg": "image/svg+xml", ".png": "image/png"}

// Logo is a template's picture. An SVG can hold scripts, so whoever serves
// one says it may run none: see the API's templateLogo.
type Logo struct {
	Type string // image/svg+xml or image/png
	Data []byte
}

func newLogo(file string, data []byte) (Logo, error) {
	l := Logo{Type: logoTypes[path.Ext(file)], Data: data}
	switch {
	case len(data) > MaxLogoSize:
		return Logo{}, fmt.Errorf("is larger than %d KiB", MaxLogoSize>>10)
	case l.Type == "image/png" && !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")),
		l.Type == "image/svg+xml" && !bytes.Contains(data, []byte("<svg")):
		return Logo{}, errors.New("is not the picture its name says")
	}
	return l, nil
}

// setLogo gives the template a logo, if it is one.
func (t *Template) setLogo(file string, data []byte) {
	l, err := newLogo(file, data)
	if err != nil {
		return
	}
	sum := sha256.Sum256(data)
	t.Logo, t.LogoID = l, hex.EncodeToString(sum[:6])
}
