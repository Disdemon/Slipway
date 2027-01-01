package firstlook

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadDockerfile(t *testing.T) {
	for name, c := range map[string]struct {
		file  string
		ports []int
		base  string
	}{
		"plain":            {"FROM node:24\nEXPOSE 3000\n", []int{3000}, ""},
		"protocols":        {"FROM a\nEXPOSE 53/udp 8080/tcp\n", []int{8080}, ""},
		"the likely one":   {"FROM a\nEXPOSE 22 443\nEXPOSE 3000 80\n", []int{80, 3000, 22, 443}, ""},
		"a range":          {"FROM a\nexpose 8000-8010\n", []int{8000}, ""},
		"a variable":       {"FROM a\nENV PORT=4000 HOST=0.0.0.0\nEXPOSE $PORT\n", []int{4000}, ""},
		"an old ENV":       {"FROM a\nENV PORT 4000\nEXPOSE ${PORT}/tcp\n", []int{4000}, ""},
		"a default":        {"FROM a\nEXPOSE ${PORT:-5000}\n", []int{5000}, ""},
		"an argument":      {"ARG P=9000\nFROM a\nARG P\nEXPOSE $P\n", []int{9000}, ""},
		"unknown":          {"FROM a\nEXPOSE $PORT\n", nil, "a"},
		"only the last":    {"FROM node AS build\nEXPOSE 3000\nFROM nginx:1.29\nCOPY --from=build /app /x\n", nil, "nginx:1.29"},
		"from a stage":     {"FROM --platform=$BUILDPLATFORM node AS Base\nENV P=3000\nEXPOSE $P\nFROM base\nCMD x\n", []int{3000}, ""},
		"base of a stage":  {"ARG V=3\nFROM php:$V AS base\nFROM base AS app\nRUN x\n", nil, "php:3"},
		"several lines":    {"FROM a\nEXPOSE 3000 \\\n  # and\n  4000\n", []int{3000, 4000}, ""},
		"another escape":   {"# escape=`\nFROM a\nEXPOSE 1 `\n 2\n", []int{1, 2}, ""},
		"a here-document":  {"FROM a\nRUN cat > /x <<'EOF'\nEXPOSE 1\nEOF\nEXPOSE 2\n", []int{2}, ""},
		"in a comment":     {"FROM a\n# EXPOSE 1\n", nil, "a"},
		"windows newlines": {"FROM a\r\nEXPOSE 3000\r\n", []int{3000}, ""},
		"empty":            {"", nil, ""},
		"nonsense":         {"FROM\nEXPOSE\nEXPOSE 99999 x\n", nil, ""},
	} {
		if got := ReadDockerfile([]byte(c.file)); !slices.Equal(got.Ports, c.ports) || got.Base != c.base {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestReadVariables(t *testing.T) {
	const file = `
# The port to listen on
PORT=3000
NODE_ENV=development

# --- Database ---
DATABASE_URL="postgresql://user:pass@localhost:5432/app?schema=public"
CACHE_URL=redis://localhost:6379
REDIS_URL=
SQLITE_URL=file:./dev.db
ASYNC_DB_URL=postgresql+asyncpg://u:p@db/x

#SMTP_HOST=smtp.example.com
JWT_SECRET=changeme
STRIPE_SECRET_KEY=sk_test_123 # from the Stripe dashboard
STRIPE_PUBLISHABLE_KEY=pk_test_1
AWS_ACCESS_KEY_ID=
# You can use: openssl rand -hex 32
ENCRYPTION_KEY=
NEXT_PUBLIC_API_KEY=abc
NEXT_PUBLIC_APP_URL=http://localhost:3000
export LOG_LEVEL = info
APP_DEBUG=true
API_BASE=http://localhost:4000/v1
MAIL_FROM='Acme <hi@acme.example>'
PORT=4000
DOKFORGE_PROJECT=x
not a line
`
	vars := ReadVariables([]byte(file))
	var got []string
	for _, v := range vars {
		s := v.Key + "=" + v.Value
		for _, f := range []struct {
			on   bool
			name string
		}{{v.Secret, "secret"}, {v.Build, "build"}, {v.Generate, "generate"}, {v.OwnAddress, "own"}, {v.Database != "", v.Database}} {
			if f.on {
				s += " " + f.name
			}
		}
		if v.Example != "" {
			s += " like " + v.Example
		}
		if v.Hint != "" {
			s += fmt.Sprintf(" (%s)", v.Hint)
		}
		got = append(got, s)
	}
	want := []string{
		"PORT=3000 (The port to listen on)",
		"NODE_ENV=production like development",
		"DATABASE_URL= secret postgres like postgresql://user:pass@localhost:5432/app?schema=public",
		"CACHE_URL= secret redis like redis://localhost:6379",
		"REDIS_URL= secret redis",
		"SQLITE_URL=file:./dev.db",
		"ASYNC_DB_URL= secret like postgresql+asyncpg://u:p@db/x",
		"JWT_SECRET= secret generate like changeme",
		"STRIPE_SECRET_KEY= secret like sk_test_123 (from the Stripe dashboard)",
		"STRIPE_PUBLISHABLE_KEY=pk_test_1",
		"AWS_ACCESS_KEY_ID=",
		"ENCRYPTION_KEY= secret generate (You can use: openssl rand -hex 32)",
		"NEXT_PUBLIC_API_KEY=abc build",
		"NEXT_PUBLIC_APP_URL= build own like http://localhost:3000",
		"LOG_LEVEL=info",
		"APP_DEBUG=false like true",
		"API_BASE= like http://localhost:4000/v1",
		"MAIL_FROM=Acme <hi@acme.example>",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if p := PortOf(vars); p != 3000 {
		t.Errorf("port %d", p)
	}
	if many := ReadVariables([]byte(strings.Repeat("x\n", 10) + func() (s string) {
		for i := range 300 {
			s += fmt.Sprintf("V%d=1\n", i)
		}
		return
	}())); len(many) != maxVariables {
		t.Errorf("%d variables", len(many))
	}
}

// Those of an app that can keep its files anywhere are offered from file
// storage, all or none.
func TestStorageVariables(t *testing.T) {
	const file = `
S3_ENDPOINT=http://localhost:9000
S3_ACCESS_KEY=
S3_SECRET_KEY=
S3_BUCKET_NAME=uploads
AWS_REGION=eu-west-1
S3_FORCE_PATH_STYLE=true
`
	want := map[string]string{"S3_ENDPOINT": "AWS_ENDPOINT_URL_S3", "S3_ACCESS_KEY": "AWS_ACCESS_KEY_ID", "S3_SECRET_KEY": "AWS_SECRET_ACCESS_KEY",
		"S3_BUCKET_NAME": "S3_BUCKET", "AWS_REGION": "AWS_REGION", "S3_FORCE_PATH_STYLE": ""}
	for _, v := range ReadVariables([]byte(file)) {
		if v.From != want[v.Key] || (v.From != "") != (v.Database == "garage") {
			t.Errorf("%s is offered %q of %q", v.Key, v.From, v.Database)
		}
	}
	// This one only knows Amazon's.
	for _, v := range ReadVariables([]byte("AWS_ACCESS_KEY_ID=\nAWS_SECRET_ACCESS_KEY=\nAWS_BUCKET=\n")) {
		if v.From != "" || v.Database != "" {
			t.Errorf("%s is offered %q", v.Key, v.From)
		}
	}
}
