//go:build integration

package integration

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lakisyaman/cloak/internal/app"
	"github.com/testcontainers/testcontainers-go"
)

func TestConnectionConfigurationAgainstLiveBackends(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t.Run("PostgresURL", func(t *testing.T) {
		pg := StartPostgres(t, ctx)
		env, shimPath := newCloakIntegrationEnv(t, "psql")
		raw := "postgresql://" + url.UserPassword(pg.Username, pg.Password).String() + "@localhost:5432/" + url.PathEscape(pg.Database) + "?sslmode=disable&application_name=cloak-url"
		runContextCommand(t, env, "psql", "context", "configure", "url", "--uri", raw)
		runContextCommand(t, env, "psql", "context", "switch", "url")
		delegate := &containerDelegate{t: t, ctx: ctx, container: pg.Container}
		var stderr bytes.Buffer
		err := app.ExecuteInvocationWithOptions(app.InvocationOptions{Paths: env.Paths, Version: "test", Argv0: shimPath, Args: []string{"-Atc", "select current_database(), current_setting('application_name')"}, Stderr: &stderr, Resolver: env.Resolver, Delegate: delegate, Store: env.Store, Secrets: env.Secrets, Env: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(delegate.output) != pg.Database+"|cloak-url" {
			t.Fatalf("unexpected query result %q", delegate.output)
		}
	})
	t.Run("MongoIndividualFields", func(t *testing.T) {
		mongo := StartMongo(t, ctx)
		env, shimPath := newCloakIntegrationEnv(t, "mongosh")
		runContextCommand(t, env, "mongosh", "context", "configure", "manual", "--host", "localhost", "--port", "27017", "--username", mongo.Username, "--password", mongo.Password, "--auth-source", "admin", "--default-database", "orders")
		runContextCommand(t, env, "mongosh", "context", "switch", "manual")
		delegate := &containerDelegate{t: t, ctx: ctx, container: mongo.Container}
		var stderr bytes.Buffer
		var lastErr error
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			lastErr = app.ExecuteInvocationWithOptions(app.InvocationOptions{Paths: env.Paths, Version: "test", Argv0: shimPath, Args: []string{"--quiet", "--eval", "db.getName()"}, Stderr: &stderr, Resolver: env.Resolver, Delegate: delegate, Store: env.Store, Secrets: env.Secrets, Env: []string{}})
			if lastErr == nil && strings.TrimSpace(delegate.output) == "orders" {
				return
			}
			time.Sleep(time.Second)
		}
		if lastErr != nil {
			t.Fatal(lastErr)
		}
		t.Fatalf("unexpected database %q", delegate.output)
	})
}
