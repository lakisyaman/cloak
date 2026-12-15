package app

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/lakisyaman/cloak/internal/connectors"
)

func TestURLWizardAsksOnlyForMissingDatabase(t *testing.T) {
	for _, cli := range []string{"psql", "mongosh"} {
		for _, hasDB := range []bool{false, true} {
			t.Run(cli+map[bool]string{true: "/database", false: "/missing"}[hasDB], func(t *testing.T) {
				env := newConnectorEnv(t)
				installTestConnector(t, env, cli)
				env.Interactive = func() bool { return true }
				raw := "postgres://alice:sentinel@localhost"
				if cli == "mongosh" {
					raw = "mongodb://alice:sentinel@localhost"
				}
				if hasDB {
					raw += "/orders"
				}
				var asked []string
				env.Prompt = func(q WizardQuestion) (string, error) {
					asked = append(asked, q.Field)
					if strings.Contains(q.Initial+q.Description, "sentinel") {
						t.Fatal("Secret Material reached prompt or review")
					}
					switch q.Field {
					case "method":
						return "url", nil
					case "uri":
						if !q.Secret {
							t.Fatal("URL not masked")
						}
						return raw, nil
					case "defaultDatabase":
						return "orders", nil
					case "review":
						return "save", nil
					default:
						t.Fatalf("unexpected prompt %s", q.Field)
						return "", nil
					}
				}
				out, err := runCommand(t, env, cli, "context", "configure", "prod")
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(out, "sentinel") {
					t.Fatal("secret echoed")
				}
				want := []string{"method", "uri"}
				if !hasDB {
					want = append(want, "defaultDatabase")
				}
				want = append(want, "review")
				if !reflect.DeepEqual(asked, want) {
					t.Fatalf("prompts %v", asked)
				}
				data, _ := os.ReadFile(env.Paths.ConfigFile)
				if bytes.Contains(data, []byte("sentinel")) {
					t.Fatal("secret persisted in metadata")
				}
				config, _ := env.Store.ReadConfig()
				ctx, _ := findContext(config, cli, "prod")
				d, _ := env.Connectors.Get(cli)
				inv, err := d.Activate(connectors.Invocation{}, ctx, env.Secrets)
				if err != nil {
					t.Fatal(err)
				}
				if cli == "psql" {
					if !strings.Contains(strings.Join(inv.Env, "\n"), "PGDATABASE=orders") {
						t.Fatal("database missing")
					}
				} else if !strings.Contains(inv.Args[0], "/orders") {
					t.Fatal("database missing")
				}
			})
		}
	}
}

func TestURLImportReplacesOldIdentityAndKeepsScopeOverrides(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	mustRun(t, env, "psql", "context", "configure", "prod", "--host", "old", "--username", "olduser", "--password", "oldsecret", "--default-database", "oldDB", "--sslmode", "require")
	mustRun(t, env, "psql", "context", "configure", "prod", "--uri", "postgres://newhost/newDB?application_name=cloak")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "psql", "prod")
	if ctx.Metadata["host"] != "newhost" || ctx.Metadata["username"] != nil || ctx.Metadata["sslmode"] != nil || len(ctx.Secrets) != 0 {
		t.Fatal("old connection values survived replacement")
	}
	d, _ := env.Connectors.Get("psql")
	inv, err := d.Activate(connectors.Invocation{Args: []string{"-d", "otherDB"}}, ctx, env.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(inv.Env, "\n")
	if strings.Contains(joined, "PGDATABASE=") || !strings.Contains(joined, "PGHOST=newhost") || !strings.Contains(joined, "PGAPPNAME=cloak") {
		t.Fatal("scope override lost connection or options")
	}
}

func TestManualMongoConfigurationAndMethodChange(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "mongosh")
	mustRun(t, env, "mongosh", "context", "configure", "prod", "--host", "localhost", "--port", "27017", "--username", "alice", "--password", "sentinel", "--auth-source", "admin", "--default-database", "orders")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "mongosh", "prod")
	if len(ctx.Metadata) != 0 || len(ctx.Secrets) != 1 {
		t.Fatal("expected one canonical secret URL")
	}
	env.Interactive = func() bool { return true }
	env.Prompt = func(q WizardQuestion) (string, error) {
		switch q.Field {
		case "method":
			return "manual", nil
		case "host":
			return "newhost", nil
		case "review":
			return "save", nil
		default:
			return q.Initial, nil
		}
	}
	mustRun(t, env, "mongosh", "context", "configure", "prod")
	config, _ = env.Store.ReadConfig()
	ctx, _ = findContext(config, "mongosh", "prod")
	raw, _ := env.Secrets.Get(ctx.Secrets["uri"])
	if !strings.Contains(raw, "@newhost:27017/orders") || !strings.Contains(raw, "sentinel") {
		t.Fatal("manual editing did not preserve Secret Material")
	}
}

func TestWizardEditAndCancellationAreAtomic(t *testing.T) {
	for _, action := range []string{"cancel", "interrupt"} {
		t.Run(action, func(t *testing.T) {
			env := newConnectorEnv(t)
			installTestConnector(t, env, "psql")
			mustRun(t, env, "psql", "context", "configure", "prod", "--host", "old", "--password", "oldsecret")
			before, _ := os.ReadFile(env.Paths.ConfigFile)
			env.Interactive = func() bool { return true }
			env.Prompt = func(q WizardQuestion) (string, error) {
				switch q.Field {
				case "method":
					return "url", nil
				case "uri":
					return "postgres://alice:newsecret@newhost/orders", nil
				case "review":
					if action == "interrupt" {
						return "", errors.New("interrupted")
					}
					return "cancel", nil
				default:
					return q.Initial, nil
				}
			}
			if _, err := runCommand(t, env, "psql", "context", "configure", "prod"); err == nil {
				t.Fatal("expected cancellation")
			}
			after, _ := os.ReadFile(env.Paths.ConfigFile)
			if !bytes.Equal(before, after) {
				t.Fatal("cancellation saved a draft")
			}
		})
	}
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	env.Interactive = func() bool { return true }
	reviews := 0
	env.Prompt = func(q WizardQuestion) (string, error) {
		switch q.Field {
		case "method":
			if reviews == 0 {
				return "manual", nil
			}
			return "url", nil
		case "host":
			return "discarded", nil
		case "password":
			return "discardedsecret", nil
		case "uri":
			return "postgres://newhost/orders", nil
		case "review":
			reviews++
			if reviews == 1 {
				return "edit", nil
			}
			return "save", nil
		default:
			return q.Initial, nil
		}
	}
	mustRun(t, env, "psql", "context", "configure", "prod")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "psql", "prod")
	if ctx.Metadata["host"] != "newhost" || len(ctx.Secrets) != 0 {
		t.Fatal("editing retained discarded identity")
	}
}

func TestManualChoiceAfterLossyURLStartsEmptyFields(t *testing.T) {
	for _, tc := range []struct{ cli, uri string }{
		{"psql", "postgresql://alice@oldhost/orders"},
		{"mongosh", "mongodb+srv://alice:sentinel@cluster.example/orders"},
	} {
		t.Run(tc.cli, func(t *testing.T) {
			env := newConnectorEnv(t)
			installTestConnector(t, env, tc.cli)
			env.Interactive = func() bool { return true }
			reviews := 0
			env.Prompt = func(q WizardQuestion) (string, error) {
				switch q.Field {
				case "method":
					if reviews == 0 {
						return "url", nil
					}
					return "manual", nil
				case "uri":
					return tc.uri, nil
				case "host":
					return "newhost", nil
				case "review":
					reviews++
					if reviews == 1 {
						return "edit", nil
					}
					return "save", nil
				default:
					return q.Initial, nil
				}
			}
			mustRun(t, env, tc.cli, "context", "configure", "prod")
			config, _ := env.Store.ReadConfig()
			ctx, _ := findContext(config, tc.cli, "prod")
			d, _ := env.Connectors.Get(tc.cli)
			inv, err := d.Activate(connectors.Invocation{}, ctx, env.Secrets)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(append(inv.Args, inv.Env...), "\n"), "newhost") {
				t.Fatalf("manual fields not saved: %#v %#v", inv.Args, inv.Env)
			}
		})
	}
}

func TestPortFlagEditsStoredMongoURL(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "mongosh")
	mustRun(t, env, "mongosh", "context", "configure", "prod", "--uri", "mongodb://alice:sentinel@db.example/app")
	mustRun(t, env, "mongosh", "context", "configure", "prod", "--port", "27018")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "mongosh", "prod")
	raw, _ := env.Secrets.Get(ctx.Secrets["uri"])
	if !strings.Contains(raw, "@db.example:27018/app") || len(ctx.Metadata) != 0 {
		t.Fatalf("port not applied to the stored URL: %q %#v", raw, ctx.Metadata)
	}
}

func TestSameURLKeepsSupplementalFields(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "mongosh")
	uri := "mongodb://alice:sentinel@db.example/app?replicaSet=rs0"
	mustRun(t, env, "mongosh", "context", "configure", "prod", "--uri", uri, "--auth-source", "admin")
	mustRun(t, env, "mongosh", "context", "configure", "prod", "--uri", uri)
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "mongosh", "prod")
	if ctx.Metadata["authSource"] != "admin" {
		t.Fatalf("unchanged URL dropped supplemental field: %#v", ctx.Metadata)
	}
}

func TestFlagURLConflictsFailWithoutSaving(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	out, err := runCommand(t, env, "psql", "context", "configure", "prod", "--uri", "postgres://alice:sentinel@host/orders", "--host", "other")
	if err == nil || strings.Contains(out+err.Error(), "sentinel") {
		t.Fatal("conflict not safely rejected")
	}
	config, _ := env.Store.ReadConfig()
	if _, ok := findContext(config, "psql", "prod"); ok {
		t.Fatal("conflict saved a Context")
	}
}

func TestReplacingURLDoesNotRequireOldSecret(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	mustRun(t, env, "psql", "context", "configure", "prod", "--host", "old", "--password", "oldsecret")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "psql", "prod")
	if err := env.Secrets.Delete(ctx.Secrets["password"]); err != nil {
		t.Fatal(err)
	}
	mustRun(t, env, "psql", "context", "configure", "prod", "--uri", "postgres://newhost/orders")
	config, _ = env.Store.ReadConfig()
	ctx, _ = findContext(config, "psql", "prod")
	if ctx.Metadata["host"] != "newhost" || len(ctx.Secrets) != 0 {
		t.Fatal("replacement retained old Secret Material")
	}
}

func TestPlainWizardEOFDoesNotAcceptDefault(t *testing.T) {
	env := newConnectorEnv(t)
	cmd := NewRootCommandWithEnv("test", env)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetErr(&bytes.Buffer{})
	_, err := askPlainWizard(cmd, WizardQuestion{Title: "Review", Initial: "save", Options: []connectors.WizardOption{{Value: "save", Label: "Save"}}})
	if err == nil {
		t.Fatal("EOF accepted the default action")
	}
}

func TestWizardBackPreservesAnswersAndRevisitsConditionalQuestion(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	env.Interactive = func() bool { return true }
	type answer struct {
		field, value, initial string
		back                  bool
	}
	script := []answer{
		{field: "method", value: "manual"},
		{field: "host", value: "oldhost"},
		{field: "port", back: true},
		{field: "host", initial: "oldhost", value: "newhost"},
		{field: "port", value: "5432"},
		{field: "username", value: "alice"},
		{field: "password", value: "sentinel"},
		{field: "sslmode", back: true},
		{field: "password", value: ""},
		{field: "sslmode", value: "require"},
		{field: "defaultDatabase", value: "orders"},
		{field: "review", back: true},
		{field: "defaultDatabase", initial: "orders", value: "analytics"},
		{field: "review", value: "save"},
	}
	i := 0
	env.Prompt = func(q WizardQuestion) (string, error) {
		if i >= len(script) {
			t.Fatalf("unexpected prompt %s", q.Field)
		}
		a := script[i]
		i++
		if q.Field != a.field {
			t.Fatalf("prompt %d: got %s, want %s", i, q.Field, a.field)
		}
		if a.initial != "" && q.Initial != a.initial {
			t.Fatalf("lost answer for %s", q.Field)
		}
		if q.Field == "password" && (q.Initial != "" || strings.Contains(q.Description, "sentinel")) {
			t.Fatal("secret was exposed while returning")
		}
		if a.back {
			if !q.CanBack {
				t.Fatal("Back is unavailable")
			}
			return "", ErrWizardBack
		}
		return a.value, nil
	}
	mustRun(t, env, "psql", "context", "configure", "back-test")
	if i != len(script) {
		t.Fatal("script was not completed")
	}
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "psql", "back-test")
	secret, _ := env.Secrets.Get(ctx.Secrets["password"])
	if ctx.Metadata["host"] != "newhost" || ctx.Metadata["defaultDatabase"] != "analytics" || secret != "sentinel" {
		t.Fatal("Back lost or failed to update answers")
	}
}

func TestWizardBackChangesBranchAndSkipsFlagFields(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	env.Interactive = func() bool { return true }
	sequence := []string{"method", "host", "method", "uri", "review", "uri", "method", "host", "port", "username", "password", "sslmode", "defaultDatabase", "review"}
	i := 0
	env.Prompt = func(q WizardQuestion) (string, error) {
		if i >= len(sequence) || q.Field != sequence[i] {
			t.Fatalf("unexpected question %d: %s", i, q.Field)
		}
		i++
		switch i {
		case 1:
			return "manual", nil
		case 2, 5, 6:
			return "", ErrWizardBack
		case 3:
			return "url", nil
		case 4:
			return "postgres://alice:sentinel@urlhost/orders", nil
		case 7:
			if q.CanBack {
				t.Fatal("first question should not have Back")
			}
			return "manual", nil
		case 8:
			if q.Initial != "urlhost" {
				t.Fatal("URL fields not loaded")
			}
			return "manualhost", nil
		case 14:
			return "save", nil
		default:
			return q.Initial, nil
		}
	}
	mustRun(t, env, "psql", "context", "configure", "back-test")
	if i != len(sequence) {
		t.Fatal("script incomplete")
	}
	// With host and URL supplied via flags, only the missing database is interactive.
	i = 0
	env.Prompt = func(q WizardQuestion) (string, error) {
		i++
		if i == 1 {
			if q.Field != "defaultDatabase" || q.CanBack {
				t.Fatal("Back led to a skipped flag")
			}
			return "orders", nil
		}
		if i == 2 {
			return "", ErrWizardBack
		}
		if i == 3 {
			if q.Field != "defaultDatabase" || q.CanBack {
				t.Fatal("Back did not return to the first actual question")
			}
			return q.Initial, nil
		}
		return "save", nil
	}
	mustRun(t, env, "psql", "context", "configure", "flags-test", "--uri", "postgres://localhost")
}

func TestPlainWizardBack(t *testing.T) {
	env := newConnectorEnv(t)
	cmd := NewRootCommandWithEnv("test", env)
	cmd.SetIn(strings.NewReader("/back\n"))
	var out bytes.Buffer
	cmd.SetErr(&out)
	_, err := askPlainWizard(cmd, WizardQuestion{Title: "Host", CanBack: true, Validate: func(string) error { return errors.New("required") }})
	if !errors.Is(err, ErrWizardBack) || !strings.Contains(out.String(), "Back") {
		t.Fatal("plain terminal Back did not bypass validation")
	}
}

// wizardAnswers replies with the given answers and otherwise accepts the prefilled value.
func wizardAnswers(answers map[string]string) func(WizardQuestion) (string, error) {
	return func(q WizardQuestion) (string, error) {
		if answer, ok := answers[q.Field]; ok {
			return answer, nil
		}
		return q.Initial, nil
	}
}

func TestWizardEmptyAnswerRemovesSavedValue(t *testing.T) {
	env := newConnectorEnv(t)
	installTestConnector(t, env, "psql")
	mustRun(t, env, "psql", "context", "configure", "prod", "--host", "db", "--port", "6000", "--username", "alice", "--password", "sentinel", "--default-database", "orders")
	env.Interactive = func() bool { return true }
	env.Prompt = wizardAnswers(map[string]string{"method": "manual", "port": "", "username": "", "defaultDatabase": "", "password": ""})
	mustRun(t, env, "psql", "context", "configure", "prod")
	config, _ := env.Store.ReadConfig()
	ctx, _ := findContext(config, "psql", "prod")
	for _, key := range []string{"port", "username", "defaultDatabase"} {
		if ctx.Metadata[key] != nil {
			t.Fatalf("an empty answer kept %s: %v", key, ctx.Metadata[key])
		}
	}
	if ctx.Metadata["host"] != "db" {
		t.Fatal("an accepted value was lost")
	}
	if secret, _ := env.Secrets.Get(ctx.Secrets["password"]); secret != "sentinel" {
		t.Fatal("an empty secret answer must keep the stored secret")
	}
	env.Prompt = wizardAnswers(map[string]string{"method": "manual", "host": ""})
	if _, err := runCommand(t, env, "psql", "context", "configure", "prod"); err == nil {
		t.Fatal("an empty answer removed a required value")
	}
}

func TestMongoWizardRemovesUsernameWithItsPassword(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		reply map[string]string
		want  string
	}{
		{"empty username", nil, map[string]string{"method": "manual", "username": ""}, "mongodb://db.example:27017/app"},
		{"cleared password", []string{"--clear", "password"}, map[string]string{"method": "manual"}, "mongodb://alice@db.example:27017/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newConnectorEnv(t)
			installTestConnector(t, env, "mongosh")
			mustRun(t, env, "mongosh", "context", "configure", "prod", "--uri", "mongodb://alice:sentinel@db.example:27017/app")
			env.Interactive = func() bool { return true }
			env.Prompt = wizardAnswers(tc.reply)
			mustRun(t, env, append([]string{"mongosh", "context", "configure", "prod"}, tc.args...)...)
			config, _ := env.Store.ReadConfig()
			ctx, _ := findContext(config, "mongosh", "prod")
			if raw, _ := env.Secrets.Get(ctx.Secrets["uri"]); raw != tc.want {
				t.Fatal("the saved URL does not match the wizard answers")
			}
		})
	}
}

func TestPlainWizardClear(t *testing.T) {
	env := newConnectorEnv(t)
	for _, tc := range []struct{ input, want string }{{"/clear\n", ""}, {"\n", "alice"}} {
		cmd := NewRootCommandWithEnv("test", env)
		cmd.SetIn(strings.NewReader(tc.input))
		cmd.SetErr(&bytes.Buffer{})
		got, err := askPlainWizard(cmd, WizardQuestion{Title: "Username", Initial: "alice", CanClear: true})
		if err != nil || got != tc.want {
			t.Fatalf("input %q: got %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
}
