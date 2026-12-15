package connectors

import (
	"reflect"
	"strings"
	"testing"
)

func TestConnectionURLImport(t *testing.T) {
	d := registryDefinition(t, "psql")
	got, err := d.NormalizeConnection(map[string]any{"uri": "postgresql://alice:p%40ss%2Fword@[::1]:5432/orders%20archive?sslmode=verify-full&application_name=cloak&connect_timeout=5"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"host": "::1", "port": int64(5432), "username": "alice", "password": "p@ss/word", "defaultDatabase": "orders archive", "sslmode": "verify-full", "applicationName": "cloak", "connectTimeout": int64(5)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected imported field names or values: %#v", got)
	}
	for _, raw := range []string{
		"postgres://u:sentinel@host/db?unmapped=sentinel",
		"postgres://u:sentinel@host/db?sslmode=require&sslmode=disable",
		"postgres://u:%ZZsentinel@host/db",
		"postgres://u:sentinel@host:invalid/db",
		"postgres://u:sentinel@host/db#fragment",
		"postgres://u:sentinel@host/%00",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := d.NormalizeConnection(map[string]any{"uri": raw})
			if err == nil {
				t.Fatal("accepted invalid or lossy URL")
			}
			if strings.Contains(err.Error(), "sentinel") {
				t.Fatal("error exposed Secret Material")
			}
		})
	}
}

func TestConnectionHostlessURL(t *testing.T) {
	psql := registryDefinition(t, "psql")
	got, err := psql.NormalizeConnection(map[string]any{"uri": "postgresql:///orders?host=/var/run/postgresql"})
	if err != nil {
		t.Fatal(err)
	}
	if got["host"] != "/var/run/postgresql" || got["defaultDatabase"] != "orders" {
		t.Fatalf("unexpected Unix-socket import: %#v", got)
	}
	// A host is still required when no URL option can supply it.
	if _, err := registryDefinition(t, "mongosh").NormalizeConnection(map[string]any{"uri": "mongodb:///orders"}); err == nil {
		t.Fatal("accepted a URL without a host")
	}
}

func TestConnectionCanonicalMongoURI(t *testing.T) {
	d := registryDefinition(t, "mongosh")
	values := map[string]any{"host": "::1", "port": "27017", "username": "alice", "password": "p@ss", "authSource": "admin", "defaultDatabase": "orders archive"}
	got, err := d.NormalizeConnection(values)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["uri"] != "mongodb://alice:p%40ss@[::1]:27017/orders%20archive?authSource=admin" {
		t.Fatal("did not store one canonical URL")
	}
	resolved, err := d.ResolveConnection(got)
	if err != nil {
		t.Fatal(err)
	}
	if resolved["password"] != "p@ss" || resolved["defaultDatabase"] != "orders archive" || resolved["authSource"] != "admin" {
		t.Fatal("components were not decoded")
	}
	if values["host"] != "::1" || values["uri"] != nil {
		t.Fatal("normalization mutated its input")
	}
	for _, raw := range []string{
		"mongodb+srv://alice:p%40ss@cluster.example/orders?authSource=admin&retryWrites=true",
		"mongodb://alice:p%40ss@first:27017,second:27018/orders?replicaSet=rs0",
	} {
		got, err := d.NormalizeConnection(map[string]any{"uri": raw})
		if err != nil {
			t.Fatal(err)
		}
		if got["uri"] != raw {
			t.Fatal("native URL options changed")
		}
		if err := d.CanEditConnectionFields(got); err == nil {
			t.Fatal("allowed a lossy method change")
		}
	}
	for _, port := range []any{"invalid", 1.5} {
		if _, err := d.NormalizeConnection(map[string]any{"host": "localhost", "port": port}); err == nil {
			t.Fatal("invalid manual port accepted")
		}
	}
}

func TestConnectionConflictAndMissingComponents(t *testing.T) {
	d := registryDefinition(t, "psql")
	values := map[string]any{"uri": "postgres://alice:sentinel@host/orders", "host": "other"}
	err := d.ValidateConnectionInput(values, map[string]bool{"host": true})
	if err == nil || strings.Contains(err.Error(), "sentinel") {
		t.Fatal("conflict was not safely rejected")
	}
	values = map[string]any{"uri": "postgres://host", "password": "sentinel", "defaultDatabase": "orders"}
	if err := d.ValidateConnectionInput(values, map[string]bool{"password": true, "defaultDatabase": true}); err != nil {
		t.Fatal(err)
	}
	normalized, err := d.NormalizeConnection(values)
	if err != nil {
		t.Fatal(err)
	}
	if normalized["password"] != "sentinel" || normalized["defaultDatabase"] != "orders" {
		t.Fatal("missing components were not supplemented")
	}
}

func TestWizardSchemaRejectsInvalidReferencesAndSecrets(t *testing.T) {
	base := `version: 1
command: custom
fields:
  host: {type: string}
  password: {type: string, secret: true}
`
	for _, wizard := range []string{
		"wizard: {steps: [{prompts: [{field: unknown}]}]}",
		"wizard: {steps: [{prompts: [{field: password, default: sentinel}]}]}",
		"wizard: {steps: [{when: {answer: later, equals: url}, prompts: [{field: host}]}]}",
		"wizard: {steps: [{when: {field: password, equals: sentinel}, prompts: [{field: host}]}]}",
		"wizard: {steps: [{when: {field: host, equals: x, missing: true}, prompts: [{field: host}]}]}",
		"wizard: {steps: [{id: method, select: [{value: url, label: URL, input: url}]}]}",
		"wizard: {steps: [{prompts: [{field: host}], script: sentinel}]}",
	} {
		if _, err := Parse([]byte(base + wizard)); err == nil {
			t.Fatalf("accepted invalid wizard %s", wizard)
		} else if strings.Contains(err.Error(), "sentinel") {
			t.Fatal("schema error leaked a value")
		}
	}
}

func TestWizardConditions(t *testing.T) {
	yes := true
	url := "url"
	c := Condition{All: []Condition{{Answer: "method", Equals: &url}, {Any: []Condition{{Field: "database", Missing: &yes}, {Field: "host", Missing: &yes}}}}}
	if !c.Matches(map[string]string{"method": "url"}, map[string]any{"host": "db"}) {
		t.Fatal("missing database should match")
	}
	if c.Matches(map[string]string{"method": "manual"}, nil) {
		t.Fatal("wrong method matched")
	}
	if c.Matches(map[string]string{"method": "url"}, map[string]any{"host": "db", "database": "orders"}) {
		t.Fatal("complete connection matched missing condition")
	}
	if !Present(false) || !Present(0) || Present("") || Present(nil) {
		t.Fatal("presence must preserve false and zero")
	}
}

func TestPostgresURLOptionsFollowLibpq(t *testing.T) {
	d := registryDefinition(t, "psql")
	got, err := d.NormalizeConnection(map[string]any{"uri": "postgresql://db/app?password=a+b%2Bc%20d&sslmode=require&channel_binding=require&gssencmode=disable"})
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{"password": "a+b+c d", "sslmode": "require", "channelBinding": "require", "gssEncMode": "disable"} {
		if got[field] != want {
			t.Fatalf("%s does not match the URL option", field)
		}
	}
}

func TestUnsupportedKeySuggestsUpdateWithoutEchoingIt(t *testing.T) {
	_, err := Parse([]byte("version: 1\ncommand: demo\nfutureKey: sentinel\nfields:\n  host: {type: string}\n"))
	if err == nil || !strings.Contains(err.Error(), "update Cloak") || strings.Contains(err.Error(), "sentinel") || strings.Contains(err.Error(), "futureKey") {
		t.Fatalf("bad error: %v", err)
	}
}
