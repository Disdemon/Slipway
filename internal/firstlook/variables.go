package firstlook

import (
	"regexp"
	"strings"
)

// ExampleFiles are the names a repository gives its example of a .env file,
// the most usual first.
var ExampleFiles = []string{".env.example", ".env.sample", ".env.template", ".env.dist", "env.example", "example.env"}

// maxVariables is how many variables of a file are offered.
const maxVariables = 100

// Variable is a variable an example file names. Value is what to start with,
// and Example what the file says when that is no value to deploy with: a
// password, or an address on somebody's own computer.
type Variable struct {
	Key     string `json:"key"`
	Value   string `json:"value,omitempty"`
	Example string `json:"example,omitempty"`
	// Hint is what the file's comments say of it.
	Hint   string `json:"hint,omitempty"`
	Secret bool   `json:"secret,omitempty"`
	// Build says that the value ends up in the built files, so the build
	// needs it too.
	Build bool `json:"build,omitempty"`
	// Generate says that any random text will do.
	Generate bool `json:"generate,omitempty"`
	// Database is the engine that this is the address of.
	Database string `json:"database,omitempty"`
	// From is the variable of the file storage that has this value, when
	// Database is its engine.
	From string `json:"from,omitempty"`
	// OwnAddress says that this is the app's own public address.
	OwnAddress bool `json:"own_address,omitempty"`
}

var (
	lineRe        = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)
	secretRe      = regexp.MustCompile(`(?i)(^|_)(SECRET|SECRETS|TOKEN|PASSWORD|PASSWD|PASS|KEY|KEYS|CREDENTIALS|DSN|SALT|PEPPER)(_|$)|PASSWORD|APIKEY`)
	notSecretRe   = regexp.MustCompile(`(?i)PUBLIC|PUBLISHABLE|_KEY_ID$|_(TTL|EXPIRY|EXPIRES|EXPIRES_IN|LIFETIME|LENGTH)$`)
	builtInRe     = regexp.MustCompile(`^(NEXT_PUBLIC|VITE|PUBLIC|REACT_APP|VUE_APP|NUXT_PUBLIC|GATSBY|EXPO_PUBLIC|NG_APP)_`)
	generateRe    = regexp.MustCompile(`^(APP|AUTH|NEXTAUTH|BETTER_AUTH|JWT|SESSION|COOKIE|CSRF|DJANGO|FLASK|PAYLOAD|TOKEN|ACCESS_TOKEN|REFRESH_TOKEN|JWT_ACCESS|JWT_REFRESH)?_?SECRET(_KEY)?(_BASE)?$`)
	localRe       = regexp.MustCompile(`(?i)(^|[/@])(localhost|127\.0\.0\.1|0\.0\.0\.0|host\.docker\.internal)([:/]|$)`)
	placeholderRe = regexp.MustCompile(`(?i)^(<.*>|\[.*\]|\{.*\}|x{3,}|\*{3,}|\.{3}|change[-_ ]?(me|this|it).*|your[-_ ].*|replace[-_ ]?(me|this).*|to[-_ ]?do|example|secret|password|insert[-_ ].*)$`)
	randomRe      = regexp.MustCompile(`(?i)\b(hex|random)\b`)
	ownURLRe      = regexp.MustCompile(`^(\w+_)?(APP|WEBAPP|WEBSITE|BASE|SITE|PUBLIC|NEXTAUTH|AUTH|WEB|ROOT|HOST|SERVER|FRONTEND|CANONICAL)_(URL|URI|ORIGIN)$|^(ORIGIN|URL)$`)
	stageRe       = regexp.MustCompile(`^(NODE|RAILS|RACK|APP|FLASK|GO|MIX|SYMFONY|ENVIRONMENT)(_ENV)?$`)
	databaseRe    = regexp.MustCompile(`^(\w+_)?(DATABASE|DB|POSTGRES|POSTGRESQL|PG|MYSQL|MARIADB|MONGO|MONGODB|REDIS|VALKEY)_(PRISMA_|DIRECT_|CONNECTION_)?(URL|URI|DSN|STRING)$`)
)

// storageRe matches what apps call the S3 storage they keep files in, and
// storageVars says which of the file storage's variables has the value.
var (
	storageRe   = regexp.MustCompile(`^(?:AWS_S3|AWS|S3|STORAGE)_(.+)$`)
	storageVars = map[string]string{
		"ENDPOINT": "AWS_ENDPOINT_URL_S3", "ENDPOINT_URL": "AWS_ENDPOINT_URL_S3", "ENDPOINT_URL_S3": "AWS_ENDPOINT_URL_S3",
		"ACCESS_KEY": "AWS_ACCESS_KEY_ID", "ACCESS_KEY_ID": "AWS_ACCESS_KEY_ID",
		"SECRET_ACCESS_KEY": "AWS_SECRET_ACCESS_KEY", "SECRET_KEY": "AWS_SECRET_ACCESS_KEY",
		"BUCKET": "S3_BUCKET", "BUCKET_NAME": "S3_BUCKET",
		"REGION": "AWS_REGION", "DEFAULT_REGION": "AWS_REGION",
	}
)

// offerStorage marks the variables that file storage could fill in. Only an
// app that lets one say where its storage is can use another than Amazon's.
func offerStorage(vars []Variable) {
	from := make([]string, len(vars))
	has := map[string]bool{}
	for i, v := range vars {
		if m := storageRe.FindStringSubmatch(v.Key); m != nil {
			from[i] = storageVars[m[1]]
			has[from[i]] = true
		}
	}
	if !has["AWS_ENDPOINT_URL_S3"] || !has["AWS_ACCESS_KEY_ID"] || !has["AWS_SECRET_ACCESS_KEY"] || !has["S3_BUCKET"] {
		return
	}
	for i := range vars {
		if from[i] != "" {
			vars[i].Database, vars[i].From, vars[i].OwnAddress = "garage", from[i], false
		}
	}
}

// engines are the databases whose addresses start with these.
var engines = map[string]string{
	"postgres": "postgres", "postgresql": "postgres", "mysql": "mysql", "mariadb": "mariadb",
	"mongodb": "mongodb", "mongodb+srv": "mongodb", "redis": "redis", "rediss": "redis", "valkey": "redis",
}

// ReadVariables reads an example of a .env file, in its order. A line it
// cannot read is left out.
func ReadVariables(content []byte) []Variable {
	var out []Variable
	at := map[string]bool{}
	var comment []string
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if text, ok := strings.CutPrefix(line, "#"); ok {
			// Neither a heading nor a variable that is commented out says
			// anything of the next one.
			if text = strings.TrimSpace(text); text == "" || strings.ContainsAny(text[:1], "#-=*") || lineRe.MatchString(text) {
				comment = nil
			} else {
				comment = append(comment, text)
			}
			continue
		}
		m := lineRe.FindStringSubmatch(line)
		if m == nil || at[m[1]] || strings.HasPrefix(m[1], "DOKFORGE_") {
			comment = nil
			continue
		}
		value, trailing := cutValue(m[2])
		if trailing != "" {
			comment = []string{trailing}
		}
		at[m[1]] = true
		out = append(out, variable(m[1], value, shorten(strings.Join(comment, " "))))
		comment = nil
		if len(out) == maxVariables {
			break
		}
	}
	offerStorage(out)
	return out
}

// cutValue takes the quotes and the comment off a value.
func cutValue(s string) (value, comment string) {
	s = strings.TrimSpace(s)
	if s != "" && (s[0] == '"' || s[0] == '\'') {
		if i := strings.IndexByte(s[1:], s[0]); i >= 0 {
			rest := strings.TrimSpace(s[i+2:])
			return s[1 : i+1], strings.TrimSpace(strings.TrimPrefix(rest, "#"))
		}
	}
	if strings.HasPrefix(s, "#") {
		return "", strings.TrimSpace(s[1:])
	}
	if i := strings.Index(s, " #"); i >= 0 {
		return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+2:])
	}
	return s, ""
}

func variable(key, value, hint string) Variable {
	v := Variable{Key: key, Hint: hint, Build: builtInRe.MatchString(key)}
	// One that names the driver too, as postgresql+asyncpg does, is not an
	// address DokForge can give.
	scheme, _, _ := strings.Cut(value, "://")
	engine := engines[scheme]
	named := databaseRe.FindStringSubmatch(key)
	filled := value != "" && !placeholderRe.MatchString(value)
	switch {
	case engine != "":
		v.Database = engine
	case named != nil && !filled && !v.Build:
		// No address to tell from: the name does, and most say DATABASE.
		v.Database = engineNamed(named[2])
	}
	v.Secret = !v.Build && (v.Database != "" || strings.Contains(value, "://") && named != nil || secretRe.MatchString(key) && !notSecretRe.MatchString(key))
	switch {
	case v.Database != "":
		v.Example = value
	case ownURLRe.MatchString(key) && (!filled || localRe.MatchString(value)):
		v.OwnAddress, v.Example = true, value
	case v.Secret:
		v.Example, v.Generate = value, generateRe.MatchString(key) || strings.Contains(hint, "openssl rand") || randomRe.MatchString(value)
	case !filled || localRe.MatchString(value):
		v.Example = value
	case stageRe.MatchString(key) && isDevelopment(value):
		v.Value, v.Example = "production", value
	case strings.HasSuffix(key, "DEBUG") && (strings.EqualFold(value, "true") || value == "1"):
		v.Value, v.Example = "false", value
	default:
		v.Value = value
	}
	return v
}

func engineNamed(word string) string {
	switch word {
	case "MYSQL":
		return "mysql"
	case "MARIADB":
		return "mariadb"
	case "MONGO", "MONGODB":
		return "mongodb"
	case "REDIS", "VALKEY":
		return "redis"
	}
	return "postgres"
}

func isDevelopment(v string) bool {
	switch strings.ToLower(v) {
	case "development", "dev", "local":
		return true
	}
	return false
}

func shorten(s string) string {
	const most = 160
	if r := []rune(s); len(r) > most {
		return strings.TrimSpace(string(r[:most])) + "…"
	}
	return s
}

// PortOf is the port an example file gives the app, or 0.
func PortOf(vars []Variable) int {
	for _, v := range vars {
		if v.Key == "PORT" {
			return tcpPort(v.Value)
		}
	}
	return 0
}
