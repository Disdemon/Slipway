package templates

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"
)

var (
	generateRe = regexp.MustCompile(`^(?:(hex|base64|alnum):([0-9]{1,3})|uuid)$`)
	// jwtRe is a token signed with another secret the template makes.
	// inputRe is a secret the person deploying the template gives.
	inputRe = regexp.MustCompile(`^input:([a-z][a-z0-9_]{0,31})$`)
	jwtRe   = regexp.MustCompile(`^jwt:([a-z0-9-]+)\.([A-Za-z0-9_]+) (\{.*\})$`)
)

// jwtLife is how long a token made for an app is good: such a token is a key
// of the app, which nobody would think to renew.
const jwtLife = 10 * 365 * 24 * time.Hour

// checkGenerate checks what [generate] says to make for one secret.
func (t *Template) checkGenerate(svc, key, spec string) error {
	if generateRe.MatchString(spec) {
		return nil
	}
	if m := inputRe.FindStringSubmatch(spec); m != nil {
		if !slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Key == m[1] && in.Kind == KindSecret }) {
			return fmt.Errorf("[generate.%s] %s is input %s, which is not one of its inputs of kind secret", svc, key, m[1])
		}
		return nil
	}
	m := jwtRe.FindStringSubmatch(spec)
	if m == nil {
		return fmt.Errorf("[generate.%s] %s = %q is not hex:N, base64:N, alnum:N, uuid, input:KEY or jwt:SERVICE.KEY {claims}", svc, key, spec)
	}
	if signer, ok := t.Generate[m[1]][m[2]]; !ok || !generateRe.MatchString(signer) {
		return fmt.Errorf("[generate.%s] %s is signed with %s.%s, which is no key the template makes", svc, key, m[1], m[2])
	}
	if _, err := claims(m[3]); err != nil {
		return fmt.Errorf("[generate.%s] %s: %w", svc, key, err)
	}
	return nil
}

func claims(text string) (map[string]any, error) {
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("the claims of the token are not JSON: %w", err)
	}
	for _, k := range []string{"iat", "exp"} {
		if _, ok := out[k]; ok {
			return nil, fmt.Errorf("the token's %s is set when it is made", k)
		}
	}
	return out, nil
}

// generateAll makes the secrets of a deploy, by service and key: those that
// are signed with another after it. An optional input nobody gave makes none.
func (t *Template) generateAll(now time.Time, inputs map[string]string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for svc, keys := range t.Generate {
		out[svc] = map[string]string{}
		for k, spec := range keys {
			if jwtRe.MatchString(spec) {
				continue
			}
			if m := inputRe.FindStringSubmatch(spec); m != nil {
				if v := inputs[m[1]]; v != "" {
					out[svc][k] = v
				}
				continue
			}
			v, err := generate(spec)
			if err != nil {
				return nil, err
			}
			out[svc][k] = v
		}
	}
	for svc, keys := range t.Generate {
		for k, spec := range keys {
			m := jwtRe.FindStringSubmatch(spec)
			if m == nil {
				continue
			}
			key := out[m[1]][m[2]]
			if key == "" {
				return nil, fmt.Errorf("%s.%s is signed with %s.%s, which is not made", svc, k, m[1], m[2])
			}
			v, err := signedToken(m[3], key, now)
			if err != nil {
				return nil, err
			}
			out[svc][k] = v
		}
	}
	return out, nil
}

// signedToken is a JSON Web Token with the given claims, signed with
// HMAC-SHA256.
func signedToken(text, key string, now time.Time) (string, error) {
	c, err := claims(text)
	if err != nil {
		return "", err
	}
	// Servers disagree about the time by a little.
	c["iat"], c["exp"] = now.Add(-time.Minute).Unix(), now.Add(jwtLife).Unix()
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString
	signed := enc([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc(body)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(signed))
	return signed + "." + enc(mac.Sum(nil)), nil
}

const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// generate makes a secret: hex:N is N random bytes as hex, base64:N is N
// random bytes in base64, alnum:N is N letters and digits, and uuid a random
// UUID.
func generate(spec string) (string, error) {
	m := generateRe.FindStringSubmatch(spec)
	if m == nil {
		return "", fmt.Errorf("secret %q is not hex:N, base64:N, alnum:N or uuid", spec)
	}
	n, _ := strconv.Atoi(m[2])
	if spec == "uuid" {
		n = 16
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	switch m[1] {
	case "":
		b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
	case "hex":
		return hex.EncodeToString(b), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(b), nil
	}
	var out bytes.Buffer
	for _, c := range b {
		// 256 is not a multiple of 62; take another byte rather than
		// favour the first letters.
		for int(c) >= 256-256%len(alnum) {
			var one [1]byte
			if _, err := rand.Read(one[:]); err != nil {
				return "", err
			}
			c = one[0]
		}
		out.WriteByte(alnum[int(c)%len(alnum)])
	}
	return out.String(), nil
}
