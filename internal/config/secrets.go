package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Credentials may be kept out of the config file in two ways:
//
//   - Whole-value environment reference: password = "${NAS_PASSWORD}"
//     (only when the entire value is ${NAME}, so ordinary values containing
//     "$" are never touched).
//   - A sibling *_file key: password_file = "/run/secrets/nas"
//     (the file's content, without trailing newline, is used; the path itself
//     may contain ${NAME} references, e.g. "${CREDENTIALS_DIRECTORY}/nas").
var (
	wholeEnvRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
	anyEnvRef   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// resolveSecrets expands environment references and *_file keys in place.
func resolveSecrets(cfg *Config) error {
	if err := resolveOptionSecrets("global", &cfg.Global.BackupOptions); err != nil {
		return err
	}
	for index := range cfg.Tasks {
		scope := fmt.Sprintf("task %q", cfg.Tasks[index].Name)
		if err := resolveOptionSecrets(scope, &cfg.Tasks[index].BackupOptions); err != nil {
			return err
		}
	}

	for name, storage := range cfg.Storage {
		scope := fmt.Sprintf("storage %q", name)
		var err error
		if storage.Username, err = expandEnvRef(storage.Username, scope+" username"); err != nil {
			return err
		}
		if storage.Password, err = resolveSecretPair(storage.Password, storage.PasswordFile, scope, "password"); err != nil {
			return err
		}
		if storage.AccessKey, err = resolveSecretPair(storage.AccessKey, storage.AccessKeyFile, scope, "access_key"); err != nil {
			return err
		}
		if storage.SecretKey, err = resolveSecretPair(storage.SecretKey, storage.SecretKeyFile, scope, "secret_key"); err != nil {
			return err
		}
		cfg.Storage[name] = storage
	}

	// A broken [webui] secret only matters to `serve`; never fail CLI commands for it.
	if hash, err := resolveSecretPair(cfg.WebUI.PasswordHash, cfg.WebUI.PasswordHashFile, "webui", "password_hash"); err != nil {
		cfg.WebUI.PasswordHash = ""
		cfg.WebUI.Problems = append(cfg.WebUI.Problems, err.Error())
	} else {
		cfg.WebUI.PasswordHash = strings.TrimSpace(hash)
	}
	return nil
}

// resolveOptionSecrets handles the encryption password of a global/task scope.
func resolveOptionSecrets(scope string, options *BackupOptions) error {
	file := ""
	if options.PasswordFile != nil {
		file = *options.PasswordFile
	}
	if options.Password == nil && strings.TrimSpace(file) == "" {
		return nil
	}
	value := ""
	if options.Password != nil {
		value = *options.Password
	}
	resolved, err := resolveSecretPair(value, file, scope, "password")
	if err != nil {
		return err
	}
	options.Password = &resolved
	return nil
}

// resolveSecretPair resolves key / key_file into the effective secret value.
func resolveSecretPair(value, file, scope, key string) (string, error) {
	file = strings.TrimSpace(file)
	if file != "" {
		if strings.TrimSpace(value) != "" {
			return "", fmt.Errorf("%s: set either %s or %s_file, not both", scope, key, key)
		}
		return readSecretFile(file, fmt.Sprintf("%s %s_file", scope, key))
	}
	return expandEnvRef(value, scope+" "+key)
}

// expandEnvRef replaces a whole-value ${NAME} reference with the environment variable.
func expandEnvRef(value, where string) (string, error) {
	match := wholeEnvRef.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return value, nil
	}
	resolved, ok := os.LookupEnv(match[1])
	if !ok || resolved == "" {
		return "", fmt.Errorf("%s references environment variable %s, which is not set or empty", where, match[1])
	}
	return resolved, nil
}

// readSecretFile reads a secret from a file, expanding ${NAME} in the path.
func readSecretFile(path, where string) (string, error) {
	var missing string
	expanded := anyEnvRef.ReplaceAllStringFunc(path, func(ref string) string {
		name := anyEnvRef.FindStringSubmatch(ref)[1]
		value, ok := os.LookupEnv(name)
		if !ok && missing == "" {
			missing = name
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("%s: path %q references environment variable %s, which is not set", where, path, missing)
	}

	data, err := os.ReadFile(expanded)
	if err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	secret := strings.TrimRight(string(data), "\r\n")
	if secret == "" {
		return "", fmt.Errorf("%s: file %q is empty", where, expanded)
	}
	return secret, nil
}
