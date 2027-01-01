package controlplane

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Disdemon/DokForge/internal/state"
)

// MaxBrandLogo is the most a logo may weigh, in bytes.
const MaxBrandLogo = 512 << 10

const maxBrandName = 40

var (
	lookName   = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)
	accentName = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// Brand returns the name and look the team gives its dashboard.
func (cp *ControlPlane) Brand(ctx context.Context) (state.Brand, error) {
	return cp.store.Brand(ctx)
}

// SetBrand changes the name and the look members start with. The logo stays.
func (cp *ControlPlane) SetBrand(ctx context.Context, b state.Brand) (state.Brand, error) {
	b.Name = strings.Join(strings.Fields(b.Name), " ")
	b.Accent = strings.ToLower(b.Accent)
	switch {
	case utf8.RuneCountInString(b.Name) > maxBrandName:
		return state.Brand{}, fmt.Errorf("%w: a name has at most %d characters", ErrInvalidArgument, maxBrandName)
	case strings.ContainsFunc(b.Name, func(r rune) bool { return !unicode.IsPrint(r) }):
		return state.Brand{}, fmt.Errorf("%w: the name has a character that cannot be shown", ErrInvalidArgument)
	case b.Look != "" && !lookName.MatchString(b.Look):
		return state.Brand{}, fmt.Errorf("%w: %q is not a theme", ErrInvalidArgument, b.Look)
	case b.Accent != "" && !accentName.MatchString(b.Accent):
		return state.Brand{}, fmt.Errorf("%w: an accent is a color such as #3b82f6", ErrInvalidArgument)
	}
	if err := cp.store.SetBrand(ctx, b, cp.now()); err != nil {
		return state.Brand{}, err
	}
	return cp.store.Brand(ctx)
}

// BrandLogo returns the logo's image.
func (cp *ControlPlane) BrandLogo(ctx context.Context) (state.BrandLogo, error) {
	return cp.store.BrandLogo(ctx)
}

// SetBrandLogo changes the logo; no data removes it.
func (cp *ControlPlane) SetBrandLogo(ctx context.Context, data []byte) (state.Brand, error) {
	l := state.BrandLogo{}
	if len(data) > 0 {
		if len(data) > MaxBrandLogo {
			return state.Brand{}, fmt.Errorf("%w: a logo weighs at most %d KB", ErrInvalidArgument, MaxBrandLogo>>10)
		}
		l = state.BrandLogo{Type: imageType(data), Data: data}
		if l.Type == "" {
			return state.Brand{}, fmt.Errorf("%w: a logo is a PNG, JPEG, WebP or SVG picture", ErrInvalidArgument)
		}
	}
	if err := cp.store.SetBrandLogo(ctx, l, cp.now()); err != nil {
		return state.Brand{}, err
	}
	return cp.store.Brand(ctx)
}

// imageType tells what kind of picture data is by looking at it, never by
// what the sender calls it; empty is none a logo can be.
func imageType(data []byte) string {
	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/webp":
		return t
	}
	head := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(head) > 4<<10 {
		head = head[:4<<10]
	}
	head = bytes.TrimSpace(head)
	if utf8.Valid(data) && bytes.HasPrefix(head, []byte("<")) && bytes.Contains(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	return ""
}
