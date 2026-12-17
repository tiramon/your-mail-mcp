package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAccountsJSONTakesPrecedenceAndUsesFileValidation(t *testing.T) {
	t.Setenv("ACCOUNT_SECRET", `p"ss\word$literal`)
	body := `{"accounts":[{"name":"work","host":"imap.example.org","user":"user@example.org","password":"${ACCOUNT_SECRET}","patterns":["INBOX","Shared/*"]},{"name":"home","host":"mail.example.org","user":"home","password":"literal"}]}`
	path := writeConfig(t, body)
	fileConfig, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACCOUNTS_JSON", body)
	envConfig, err := loadConfig(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fileConfig, envConfig) {
		t.Fatalf("environment and file must use identical expansion and defaults: file=%+v env=%+v", fileConfig, envConfig)
	}
	if envConfig.Accounts[0].Password != `p"ss\word$literal` {
		t.Fatal("password was not expanded byte-for-byte after parsing JSON")
	}
	if envConfig.Accounts[1].Port != 993 || envConfig.Accounts[1].TLS != "imaps" {
		t.Fatal("defaults were not applied to environment configuration")
	}
	// Existing, malformed files must not be read when the environment wins.
	if _, err := loadConfig(writeConfig(t, "not JSON")); err != nil {
		t.Fatalf("ACCOUNTS_JSON should take precedence over the file: %v", err)
	}
}

func TestAccountsJSONErrorsNeverFallBackToFile(t *testing.T) {
	path := writeConfig(t, `{"accounts":[{"name":"valid","host":"h","user":"u","password":"p"}]}`)
	for _, tc := range []struct {
		name, input, want string
	}{
		{"invalid JSON", `{"accounts":`, "ACCOUNTS_JSON"},
		{"empty password", `{"accounts":[{"name":"x","host":"h","user":"u","password":"${NO_SUCH_SECRET}"}]}`, "password"},
		{"duplicate names", `{"accounts":[{"name":"x","host":"h","user":"u","password":"p"},{"name":"x","host":"h","user":"u","password":"p"}]}`, "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACCOUNTS_JSON", tc.input)
			_, err := loadConfig(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error mentioning %q", err, tc.want)
			}
		})
	}
}

func TestAccountsJSONEmptyFallsBackToFile(t *testing.T) {
	t.Setenv("ACCOUNTS_JSON", "")
	path := writeConfig(t, `{"accounts":[{"name":"file","host":"h","user":"u","password":"p"}]}`)
	cfg, err := loadConfig(path)
	if err != nil || len(cfg.Accounts) != 1 || cfg.Accounts[0].Name != "file" {
		t.Fatalf("file fallback: cfg=%+v err=%v", cfg, err)
	}
}

func TestLoadEnvAcceptsAccountsJSONWithoutConfigPath(t *testing.T) {
	t.Setenv("CONFIG", "")
	t.Setenv("MAILDIR", "/mail")
	t.Setenv("INDEX", "/index")
	t.Setenv("ACCOUNTS_JSON", `{"accounts":[]}`)
	if _, err := loadEnv(); err != nil {
		t.Fatalf("CONFIG should not be required when ACCOUNTS_JSON is present: %v", err)
	}
	t.Setenv("ACCOUNTS_JSON", "")
	if _, err := loadEnv(); err == nil {
		t.Fatal("both CONFIG and ACCOUNTS_JSON missing must be rejected")
	}
}

// Portainer writes its stack variables to stack.env and gives the file to
// Compose as --env-file. Exercise both interpolation paths without starting
// Docker services or touching any production volumes.
func TestPortainerComposePreservesAccountPlaceholdersAndSecrets(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker compose is not installed")
	}
	if err := exec.Command(docker, "compose", "version").Run(); err != nil {
		t.Skip("docker compose is not available")
	}
	root := t.TempDir()
	compose, err := os.ReadFile("compose.portainer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), compose, 0o600); err != nil {
		t.Fatal(err)
	}
	// Portainer's stack.env writer writes values verbatim. Single-quoted
	// values are dotenv syntax, not literal JSON/password characters.
	stack := "ACCOUNTS_JSON='{\"accounts\":[{\"name\":\"work\",\"host\":\"imap.example.org\",\"user\":\"u\",\"password\":\"${WORK_PASS}\"}]}'\n" +
		"WORK_PASS='p\"ss\\word$literal'\n" +
		"OAUTH_PASSPHRASE='pass$phrase'\n"
	if err := os.WriteFile(filepath.Join(root, "stack.env"), []byte(stack), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(docker, "compose", "--env-file", "stack.env", "-f", "compose.yaml", "config", "--format", "json")
	cmd.Dir = root
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "ACCOUNTS_JSON", "WORK_PASS", "OAUTH_PASSPHRASE", "BIND_ADDRESS", "HOST_PORT", "PUBLIC_URL", "SYNC_INTERVAL", "SYNC_TIMEOUT", "COMPOSE_FILE", "COMPOSE_PROJECT_NAME":
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("compose config failed: %v\n%s", err, out)
	}
	var rendered struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(out, &rendered); err != nil {
		t.Fatalf("parse compose config: %v", err)
	}
	env := rendered.Services["your-mail-mcp"].Environment
	// "compose config" escapes dollars as $$ in its rendered output so it can
	// itself be parsed as Compose input. Undo that serialization escape to
	// check what the container receives.
	for key, value := range env {
		env[key] = strings.ReplaceAll(value, "$$", "$")
	}
	if !strings.Contains(env["ACCOUNTS_JSON"], "${WORK_PASS}") {
		t.Fatal("Compose must not expand the password placeholder inside account JSON")
	}
	if env["WORK_PASS"] != `p"ss\word$literal` || env["OAUTH_PASSPHRASE"] != `pass$phrase` {
		t.Fatal("Compose changed a password or passphrase containing special characters")
	}
	t.Setenv("ACCOUNTS_JSON", env["ACCOUNTS_JSON"])
	t.Setenv("WORK_PASS", env["WORK_PASS"])
	cfg, err := loadConfig("")
	if err != nil || len(cfg.Accounts) != 1 || cfg.Accounts[0].Password != env["WORK_PASS"] {
		t.Fatalf("rendered configuration did not load correctly: %v", err)
	}
}
