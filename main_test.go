package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func lookupIn(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

func TestExpandTemplate(t *testing.T) {
	env := map[string]string{
		"USER":  "app",
		"PASS":  "p@ss:w/rd %#?+ ~",
		"EMPTY": "",
	}

	tests := []struct {
		name string
		tpl  string
		want string
	}{
		{"no placeholders", "plain text", "plain text"},
		{"empty template", "", ""},
		{"simple", "${USER}", "app"},
		{"embedded", "postgres://${USER}@db/app", "postgres://app@db/app"},
		{"multiple", "${USER}:${USER}", "app:app"},
		{"set but empty", "a${EMPTY}b", "ab"},
		{"default when unset", "${MISSING:-fallback}", "fallback"},
		{"default when empty", "${EMPTY:-fallback}", "fallback"},
		{"default not used when set", "${USER:-fallback}", "app"},
		{"empty default", "a${MISSING:-}b", "ab"},
		{"default with colons and slashes", "${MISSING:-redis://cache:6379/0}", "redis://cache:6379/0"},
		{"default is literal", "${MISSING:-$USER}", "$USER"},
		{"urlencode", "${PASS:urlencode}", "p%40ss%3Aw%2Frd%20%25%23%3F%2B%20~"},
		{"urlencode unreserved", "${X:urlencode:-Az09-._~}", "Az09-._~"},
		{"urlencode default", "${MISSING:urlencode:-a b@c}", "a%20b%40c"},
		{"urlencode set value ignores default", "${USER:urlencode:-x}", "app"},
		{"escaped dollar", "$$", "$"},
		{"escaped dollar before brace", "$${USER}", "${USER}"},
		{"double escaped", "$$$$", "$$"},
		{"escape then placeholder", "$$${USER}", "$app"},
		{"underscore name", "${_A1}", "x"},
		{"modifier-like text in default is literal", "${MISSING:-x:urlencode}", "x:urlencode"},
	}

	env["_A1"] = "x"

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := expandTemplate(tt.tpl, lookupIn(env))
			if err != nil {
				t.Fatalf("expandTemplate(%q) returned error: %v", tt.tpl, err)
			}
			if got != tt.want {
				t.Errorf("expandTemplate(%q) = %q, want %q", tt.tpl, got, tt.want)
			}
		})
	}
}

func TestExpandTemplateErrors(t *testing.T) {
	env := map[string]string{"USER": "app"}

	tests := []struct {
		name    string
		tpl     string
		wantErr string
	}{
		{"unset without default", "${MISSING}", "MISSING is not set"},
		{"unset with urlencode", "${MISSING:urlencode}", "MISSING is not set"},
		{"dangling dollar", "abc$", "offset 3"},
		{"shell style", "$USER", "offset 0"},
		{"dollar before other char", "a$-b", "offset 1"},
		{"unclosed", "${USER", "unclosed"},
		{"empty name", "${}", "invalid variable name"},
		{"name starting with digit", "${1A}", "invalid variable name"},
		{"invalid char in name", "${US-ER}", "unsupported expression"},
		{"unknown modifier", "${USER:upper}", "unsupported expression"},
		{"default without colon", "${USER-x}", "unsupported expression"},
		{"modifier with suffix", "${USER:urlencodex}", "unsupported expression"},
		{"double modifier", "${USER:urlencode:urlencode}", "unsupported expression"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := expandTemplate(tt.tpl, lookupIn(env))
			if err == nil {
				t.Fatalf("expandTemplate(%q) expected error containing %q, got nil", tt.tpl, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expandTemplate(%q) error = %q, want it to contain %q", tt.tpl, err, tt.wantErr)
			}
		})
	}
}

func TestExpandTemplateErrorDoesNotLeakDefault(t *testing.T) {
	for _, tpl := range []string{"${USER:bogus:-s3cr3t}", "${USER-s3cr3t}", "${MISSING:-s3cr3t"} {
		_, err := expandTemplate(tpl, lookupIn(map[string]string{"USER": "x"}))
		if err == nil {
			t.Fatalf("expandTemplate(%q) expected error", tpl)
		}
		if strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("expandTemplate(%q) error must not contain the default, got %v", tpl, err)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg, err := loadConfig(map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.fileSuffix != "_FILE" || cfg.templateSuffix != "_TEMPLATE" {
			t.Errorf("unexpected suffixes %q / %q", cfg.fileSuffix, cfg.templateSuffix)
		}
		if cfg.include != nil || cfg.exclude != nil {
			t.Error("include/exclude must be nil when not configured")
		}
	})

	t.Run("custom suffixes", func(t *testing.T) {
		cfg, err := loadConfig(map[string]string{
			"FILEENV_FILE_SUFFIX":     "__FILE",
			"FILEENV_TEMPLATE_SUFFIX": "__TPL",
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.fileSuffix != "__FILE" || cfg.templateSuffix != "__TPL" {
			t.Errorf("unexpected suffixes %q / %q", cfg.fileSuffix, cfg.templateSuffix)
		}
	})

	t.Run("include list", func(t *testing.T) {
		cfg, err := loadConfig(map[string]string{"FILEENV_INCLUDE": " A_FILE , ,B_TEMPLATE"})
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.include) != 2 {
			t.Errorf("unexpected include list %v", cfg.include)
		}
	})

	errorCases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"removed FILEENV_SUFFIX", map[string]string{"FILEENV_SUFFIX": "_FILE"}, "FILEENV_FILE_SUFFIX"},
		{"empty file suffix", map[string]string{"FILEENV_FILE_SUFFIX": ""}, "must not be empty"},
		{"empty template suffix", map[string]string{"FILEENV_TEMPLATE_SUFFIX": ""}, "must not be empty"},
		{"equal suffixes", map[string]string{"FILEENV_TEMPLATE_SUFFIX": "_FILE"}, "must not end with"},
		{"template ends with file suffix", map[string]string{"FILEENV_TEMPLATE_SUFFIX": "_TEMPLATE_FILE"}, "must not end with"},
		{"file ends with template suffix", map[string]string{"FILEENV_FILE_SUFFIX": "_FILE_TEMPLATE"}, "must not end with"},
		{"include and exclude", map[string]string{"FILEENV_INCLUDE": "A", "FILEENV_EXCLUDE": "B"}, "cannot be set at the same time"},
	}

	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(tt.env)
			if err == nil {
				t.Fatalf("expected error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustConfig(t *testing.T, env map[string]string) config {
	t.Helper()
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func assertEnv(t *testing.T, env map[string]string, key, want string) {
	t.Helper()
	got, ok := env[key]
	if !ok {
		t.Errorf("%s is not set, want %q", key, want)
		return
	}
	if got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

func assertUnset(t *testing.T, env map[string]string, key string) {
	t.Helper()
	if v, ok := env[key]; ok {
		t.Errorf("%s should be unset, got %q", key, v)
	}
}

func TestResolveEnv(t *testing.T) {
	t.Run("files then templates", func(t *testing.T) {
		env := map[string]string{
			"DB_USER":               "app",
			"DB_PASSWORD_FILE":      writeFile(t, "p@ss word\n"),
			"DATABASE_URL_TEMPLATE": "postgres://${DB_USER}:${DB_PASSWORD:urlencode}@db:5432/app",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "DB_PASSWORD", "p@ss word")
		assertEnv(t, env, "DATABASE_URL", "postgres://app:p%40ss%20word@db:5432/app")
		assertUnset(t, env, "DB_PASSWORD_FILE")
		assertUnset(t, env, "DATABASE_URL_TEMPLATE")
	})

	t.Run("template from file", func(t *testing.T) {
		env := map[string]string{
			"HOST":                       "db",
			"DATABASE_URL_TEMPLATE_FILE": writeFile(t, "postgres://${HOST}/app\r\n"),
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "DATABASE_URL", "postgres://db/app")
		assertUnset(t, env, "DATABASE_URL_TEMPLATE")
		assertUnset(t, env, "DATABASE_URL_TEMPLATE_FILE")
	})

	t.Run("templates do not see each other", func(t *testing.T) {
		env := map[string]string{
			"A_TEMPLATE": "a",
			"B_TEMPLATE": "${A:-unset}",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "A", "a")
		assertEnv(t, env, "B", "unset")
	})

	t.Run("template sees original value of its target", func(t *testing.T) {
		env := map[string]string{
			"URL":          "old",
			"URL_TEMPLATE": "${URL}-new",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "URL", "old-new")
	})

	t.Run("suffixed values win over existing values", func(t *testing.T) {
		env := map[string]string{
			"PASS":         "old",
			"PASS_FILE":    writeFile(t, "new"),
			"URL":          "old",
			"URL_TEMPLATE": "new",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "PASS", "new")
		assertEnv(t, env, "URL", "new")
	})

	t.Run("bare suffixes are ignored", func(t *testing.T) {
		env := map[string]string{
			"_FILE":     "/does/not/exist",
			"_TEMPLATE": "${MISSING}",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "_FILE", "/does/not/exist")
		assertEnv(t, env, "_TEMPLATE", "${MISSING}")
	})

	t.Run("control variables are left alone", func(t *testing.T) {
		env := map[string]string{
			"FILEENV_FILE_SUFFIX":     "_FILE",
			"FILEENV_TEMPLATE_SUFFIX": "_TEMPLATE",
			"FILEENV_EXCLUDE":         "SSL_CERT_FILE",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		if len(env) != 3 {
			t.Errorf("unexpected env %v", env)
		}
	})

	t.Run("exclude applies to both mechanisms", func(t *testing.T) {
		env := map[string]string{
			"FILEENV_EXCLUDE": "SSL_CERT_FILE,FOO_TEMPLATE",
			"SSL_CERT_FILE":   "/does/not/exist",
			"FOO_TEMPLATE":    "${MISSING}",
			"BAR_TEMPLATE":    "bar",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "SSL_CERT_FILE", "/does/not/exist")
		assertEnv(t, env, "FOO_TEMPLATE", "${MISSING}")
		assertEnv(t, env, "BAR", "bar")
	})

	t.Run("include applies to both mechanisms", func(t *testing.T) {
		env := map[string]string{
			"FILEENV_INCLUDE": "PASS_FILE,URL_TEMPLATE",
			"PASS_FILE":       writeFile(t, "secret"),
			"OTHER_FILE":      "/does/not/exist",
			"URL_TEMPLATE":    "x${PASS}",
			"OTHER_TEMPLATE":  "${MISSING}",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "PASS", "secret")
		assertEnv(t, env, "URL", "xsecret")
		assertEnv(t, env, "OTHER_FILE", "/does/not/exist")
		assertEnv(t, env, "OTHER_TEMPLATE", "${MISSING}")
	})

	t.Run("custom suffixes", func(t *testing.T) {
		env := map[string]string{
			"FILEENV_FILE_SUFFIX":     "__PATH",
			"FILEENV_TEMPLATE_SUFFIX": "__TPL",
			"PASS__PATH":              writeFile(t, "secret"),
			"URL__TPL":                "${PASS}",
			"KEEP_TEMPLATE":           "${MISSING}",
		}
		if err := resolveEnv(mustConfig(t, env), env); err != nil {
			t.Fatal(err)
		}
		assertEnv(t, env, "PASS", "secret")
		assertEnv(t, env, "URL", "secret")
		assertEnv(t, env, "KEEP_TEMPLATE", "${MISSING}")
	})

	t.Run("unreadable file", func(t *testing.T) {
		env := map[string]string{"PASS_FILE": filepath.Join(t.TempDir(), "missing")}
		err := resolveEnv(mustConfig(t, env), env)
		if err == nil || !strings.Contains(err.Error(), "PASS_FILE") {
			t.Errorf("expected error naming PASS_FILE, got %v", err)
		}
	})

	t.Run("template error names the variable", func(t *testing.T) {
		env := map[string]string{"URL_TEMPLATE": "${MISSING}"}
		err := resolveEnv(mustConfig(t, env), env)
		if err == nil || !strings.Contains(err.Error(), "URL_TEMPLATE") || !strings.Contains(err.Error(), "MISSING") {
			t.Errorf("expected error naming URL_TEMPLATE and MISSING, got %v", err)
		}
	})
}
