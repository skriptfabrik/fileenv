// fileenv prepares the environment for a program and then executes it.
//
// It runs two passes over its environment:
//
//  1. Variables with the "_FILE" suffix (configurable via FILEENV_FILE_SUFFIX)
//     are file references: fileenv reads the referenced file and sets a
//     variable without the suffix to its content.
//  2. Variables with the "_TEMPLATE" suffix (configurable via
//     FILEENV_TEMPLATE_SUFFIX) are templates: fileenv expands ${NAME}
//     placeholders with values from the environment produced by pass 1 and
//     sets a variable without the suffix to the result.
//
// In both passes the suffixed variable is removed afterwards. Both passes can
// be filtered via FILEENV_EXCLUDE/FILEENV_INCLUDE. Finally, fileenv executes
// the program passed as an argument via exec() (replacing the current
// process, PID is preserved -> signals work correctly, no additional init
// process needed).
//
// Example:
//
//	DB_PASSWORD_FILE=/run/secrets/db_password \
//	DATABASE_URL_TEMPLATE='postgres://app:${DB_PASSWORD:urlencode}@db/app' \
//	fileenv -- myapp --serve
//
// -> reads /run/secrets/db_password, sets DB_PASSWORD=<content>, sets
// DATABASE_URL=postgres://app:<encoded content>@db/app, removes
// DB_PASSWORD_FILE and DATABASE_URL_TEMPLATE, then exec's "myapp --serve"
// with the complete environment.
package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
)

const (
	defaultFileSuffix     = "_FILE"
	defaultTemplateSuffix = "_TEMPLATE"
)

// Names of fileenv's own configuration variables. These are never
// themselves treated as candidates for resolution.
const (
	fileSuffixEnvVar     = "FILEENV_FILE_SUFFIX"
	templateSuffixEnvVar = "FILEENV_TEMPLATE_SUFFIX"
	excludeEnvVar        = "FILEENV_EXCLUDE"
	includeEnvVar        = "FILEENV_INCLUDE"

	// removedSuffixEnvVar was replaced by FILEENV_FILE_SUFFIX in v2. It is
	// still recognized so that an old configuration fails loudly instead of
	// being silently ignored.
	removedSuffixEnvVar = "FILEENV_SUFFIX"
)

// version is set during the release build via -ldflags "-X main.version=...".
var version = "dev"

// config holds fileenv's own settings, derived from its FILEENV_* environment variables.
type config struct {
	fileSuffix     string
	templateSuffix string
	exclude        map[string]struct{} // nil if FILEENV_EXCLUDE is not set
	include        map[string]struct{} // nil if FILEENV_INCLUDE is not set
}

// main is the entry point of fileenv. It checks for the "--version" flag,
// prepares the environment, and exec's the target command.
func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println("fileenv", version)
		return
	}

	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fileenv:", err)
		os.Exit(1)
	}
}

// run is the main logic of fileenv. It loads the configuration, resolves
// file references and templates, and exec's the target command.
func run() error {
	args := os.Args[1:]

	// Allow an optional "--" between fileenv's own options (currently none)
	// and the command to execute, but also work without "--".
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}

	if len(args) == 0 {
		return fmt.Errorf("no command given (usage: fileenv [--] <cmd> [args...])")
	}

	original := environMap(os.Environ())

	cfg, err := loadConfig(original)
	if err != nil {
		return err
	}

	env := make(map[string]string, len(original))
	for k, v := range original {
		env[k] = v
	}

	if err := resolveEnv(cfg, env); err != nil {
		return err
	}

	// Apply the changes to the process environment, so that the command
	// lookup below also sees e.g. a PATH that was resolved from a file.
	if err := applyEnv(original, env); err != nil {
		return err
	}

	binPath, err := exec.LookPath(args[0])
	if err != nil {
		return fmt.Errorf("cannot find %q: %w", args[0], err)
	}

	// syscall.Exec fully replaces the current process (like exec(3) in C).
	// This preserves PID 1 (if the binary runs as PID 1), and
	// signals (e.g. SIGTERM from "docker stop") go directly to the target process.
	if err := syscall.Exec(binPath, args, os.Environ()); err != nil {
		return fmt.Errorf("exec of %q failed: %w", args[0], err)
	}
	return nil // never reached
}

// environMap converts a list of "KEY=value" entries into a map.
func environMap(environ []string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, kv := range environ {
		if key, val, found := strings.Cut(kv, "="); found {
			env[key] = val
		}
	}
	return env
}

// applyEnv changes the process environment from original to env, touching
// only the variables that were added, changed or removed.
func applyEnv(original, env map[string]string) error {
	for key := range original {
		if _, ok := env[key]; !ok {
			if err := os.Unsetenv(key); err != nil {
				return fmt.Errorf("cannot unset %s: %w", key, err)
			}
		}
	}
	for key, val := range env {
		if old, ok := original[key]; ok && old == val {
			continue
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("cannot set %s: %w", key, err)
		}
	}
	return nil
}

// loadConfig reads fileenv's own FILEENV_* variables from env.
func loadConfig(env map[string]string) (config, error) {
	if _, ok := env[removedSuffixEnvVar]; ok {
		return config{}, fmt.Errorf("%s was removed in v2, use %s instead", removedSuffixEnvVar, fileSuffixEnvVar)
	}

	cfg := config{
		fileSuffix:     defaultFileSuffix,
		templateSuffix: defaultTemplateSuffix,
	}

	for _, s := range []struct {
		name   string
		target *string
	}{
		{fileSuffixEnvVar, &cfg.fileSuffix},
		{templateSuffixEnvVar, &cfg.templateSuffix},
	} {
		if v, ok := env[s.name]; ok {
			if v == "" {
				return config{}, fmt.Errorf("%s must not be empty", s.name)
			}
			*s.target = v
		}
	}

	// A variable ending in both suffixes would be ambiguous.
	if strings.HasSuffix(cfg.fileSuffix, cfg.templateSuffix) || strings.HasSuffix(cfg.templateSuffix, cfg.fileSuffix) {
		return config{}, fmt.Errorf("file suffix %q and template suffix %q must not end with one another", cfg.fileSuffix, cfg.templateSuffix)
	}

	// FILEENV_INCLUDE and FILEENV_EXCLUDE are mutually exclusive.
	excludeRaw, hasExclude := env[excludeEnvVar]
	includeRaw, hasInclude := env[includeEnvVar]

	if hasExclude && hasInclude {
		return config{}, fmt.Errorf("%s and %s cannot be set at the same time", excludeEnvVar, includeEnvVar)
	}

	cfg.exclude = parseList(excludeRaw, hasExclude)
	cfg.include = parseList(includeRaw, hasInclude)

	return cfg, nil
}

// parseList splits a comma-separated list of variable names.
// It returns nil if the variable wasn't set at all, distinguishing
// "not configured" from "configured but empty".
func parseList(raw string, present bool) map[string]struct{} {
	if !present {
		return nil
	}

	set := make(map[string]struct{})
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			set[item] = struct{}{}
		}
	}
	return set
}

// isControlVar reports whether key is one of fileenv's own
// configuration variables, which are never resolved themselves.
func isControlVar(key string) bool {
	switch key {
	case fileSuffixEnvVar, templateSuffixEnvVar, excludeEnvVar, includeEnvVar, removedSuffixEnvVar:
		return true
	default:
		return false
	}
}

// candidates returns the sorted names of all variables in env that end in
// suffix and pass the include/exclude filter, together with the target
// variable names derived by removing the suffix.
func (cfg config) candidates(env map[string]string, suffix string) (keys, targets []string) {
	for key := range env {
		if isControlVar(key) || !strings.HasSuffix(key, suffix) {
			continue
		}

		if cfg.include != nil {
			if _, ok := cfg.include[key]; !ok {
				continue
			}
		} else if cfg.exclude != nil {
			if _, ok := cfg.exclude[key]; ok {
				continue
			}
		}

		// Ignore variables that consist of the suffix only.
		if strings.TrimSuffix(key, suffix) == "" {
			continue
		}

		keys = append(keys, key)
	}

	sort.Strings(keys)
	for _, key := range keys {
		targets = append(targets, strings.TrimSuffix(key, suffix))
	}
	return keys, targets
}

// replace removes all keys from env and then sets targets[i] to values[i].
// Removing first keeps the result independent of the processing order, even
// if a target happens to be the name of another processed variable.
func replace(env map[string]string, keys, targets, values []string) {
	for _, key := range keys {
		delete(env, key)
	}
	for i, target := range targets {
		env[target] = values[i]
	}
}

// resolveEnv resolves file references first and templates second, modifying
// env in place.
func resolveEnv(cfg config, env map[string]string) error {
	if err := resolveFiles(cfg, env); err != nil {
		return err
	}
	return resolveTemplates(cfg, env)
}

// resolveFiles reads the files referenced by variables with the file suffix
// and replaces each of them with a variable without the suffix.
func resolveFiles(cfg config, env map[string]string) error {
	keys, targets := cfg.candidates(env, cfg.fileSuffix)
	values := make([]string, len(keys))

	for i, key := range keys {
		data, err := os.ReadFile(env[key])
		if err != nil {
			return fmt.Errorf("cannot read file for %s (%s): %w", key, env[key], err)
		}

		// Remove trailing newline, as most secret files have
		// (e.g. created via "echo" instead of "printf").
		values[i] = strings.TrimRight(string(data), "\r\n")
	}

	replace(env, keys, targets, values)
	return nil
}

// resolveTemplates expands variables with the template suffix and replaces
// each of them with a variable without the suffix. All templates are
// expanded against the same snapshot of env, so templates never see the
// results of other templates.
func resolveTemplates(cfg config, env map[string]string) error {
	keys, targets := cfg.candidates(env, cfg.templateSuffix)
	values := make([]string, len(keys))

	lookup := func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}

	for i, key := range keys {
		v, err := expandTemplate(env[key], lookup)
		if err != nil {
			return fmt.Errorf("cannot expand %s: %w", key, err)
		}
		values[i] = v
	}

	replace(env, keys, targets, values)
	return nil
}

// expandTemplate replaces placeholders in tpl:
//
//	${NAME}                     value of NAME, error if unset
//	${NAME:-default}            value of NAME, or default if NAME is unset or empty
//	${NAME:urlencode}           value of NAME, percent-encoded
//	${NAME:urlencode:-default}  same with a default, which is encoded as well
//	$$                          a literal "$"
//
// Error messages name variables and offsets, but never values or defaults.
func expandTemplate(tpl string, lookup func(string) (string, bool)) (string, error) {
	var b strings.Builder

	for i := 0; i < len(tpl); {
		c := tpl[i]
		if c != '$' {
			b.WriteByte(c)
			i++
			continue
		}

		if i+1 < len(tpl) && tpl[i+1] == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}

		if i+1 >= len(tpl) || tpl[i+1] != '{' {
			return "", fmt.Errorf(`"$" at offset %d must be followed by "{" or "$" (use "$$" for a literal "$")`, i)
		}

		end := strings.IndexByte(tpl[i+2:], '}')
		if end < 0 {
			return "", fmt.Errorf(`unclosed "${" at offset %d`, i)
		}

		v, err := expandPlaceholder(tpl[i+2:i+2+end], i, lookup)
		if err != nil {
			return "", err
		}
		b.WriteString(v)
		i += 2 + end + 1
	}

	return b.String(), nil
}

// expandPlaceholder evaluates the expression between "${" and "}" of a
// placeholder starting at offset in the template.
func expandPlaceholder(expr string, offset int, lookup func(string) (string, bool)) (string, error) {
	n := nameLength(expr)
	if n == 0 {
		return "", fmt.Errorf("invalid variable name at offset %d", offset)
	}
	name, rest := expr[:n], expr[n:]

	const (
		urlencodeModifier = ":urlencode"
		defaultOperator   = ":-"
	)

	encode := false
	if after, ok := strings.CutPrefix(rest, urlencodeModifier); ok && (after == "" || strings.HasPrefix(after, defaultOperator)) {
		encode = true
		rest = after
	}

	var def string
	hasDefault := false
	if after, ok := strings.CutPrefix(rest, defaultOperator); ok {
		def, hasDefault = after, true
	} else if rest != "" {
		return "", fmt.Errorf("unsupported expression for %s at offset %d", name, offset)
	}

	v, ok := lookup(name)
	switch {
	case hasDefault && v == "":
		v = def
	case !ok:
		return "", fmt.Errorf("%s is not set (referenced at offset %d)", name, offset)
	}

	if encode {
		v = urlEncode(v)
	}
	return v, nil
}

// nameLength returns the length of the variable name at the start of s,
// matching [A-Za-z_][A-Za-z0-9_]*, or 0 if s does not start with one.
func nameLength(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_', 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z':
		case '0' <= c && c <= '9' && i > 0:
		default:
			return i
		}
	}
	return len(s)
}

// urlEncode percent-encodes everything except the unreserved characters of
// RFC 3986 (A-Z a-z 0-9 - . _ ~), which makes the result safe in every part
// of a URL, including the userinfo. url.QueryEscape does exactly that, except
// that it encodes a space as "+"; a literal "+" is already encoded as "%2B",
// so replacing "+" afterwards is unambiguous.
func urlEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
