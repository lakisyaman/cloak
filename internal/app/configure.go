package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/lakisyaman/cloak/internal/connectors"
	"github.com/lakisyaman/cloak/internal/contextstore"
	"github.com/lakisyaman/cloak/internal/secrets"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func newContextConfigureCommand(env CommandEnv, name string) *cobra.Command {
	def, loadErr := env.Connectors.Get(name)
	var clear []string
	cmd := &cobra.Command{Use: "configure <name>", Short: "Create or repair Context values (wizard in an interactive terminal)", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if loadErr != nil {
			return loadErr
		}
		return configureContext(cmd, env, def, args[0], clear)
	}
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("invalid configuration flags; run cloak %s context configure --help", name)
	})
	cmd.Flags().StringSliceVar(&clear, "clear", nil, "clear optional fields by configuration flag name (comma-separated or repeated)")
	if def != nil {
		for _, fieldName := range def.FieldNames() {
			field := def.Fields[fieldName]
			help := field.Type
			if field.Required {
				help += " (required)"
			}
			if field.Secret {
				help += " (stored in keyring)"
			}
			flag := field.FlagName(fieldName)
			cmd.Flags().String(flag, "", help)
			if field.Type == "boolean" {
				cmd.Flags().Lookup(flag).NoOptDefVal = "true"
			}
		}
	}
	return cmd
}

func configureContext(cmd *cobra.Command, env CommandEnv, def *connectors.Definition, name string, clear []string) error {
	if err := validateContextName(name); err != nil {
		return err
	}
	config, err := env.Store.ReadConfig()
	if err != nil {
		return err
	}
	// Work on a detached copy so failed validation/writes cannot alter a Store's
	// in-memory state. New secret references are committed with the metadata.
	encoded, err := json.Marshal(config)
	if err != nil {
		return err
	}
	var detached contextstore.Config
	if err = json.Unmarshal(encoded, &detached); err != nil {
		return err
	}
	config = detached
	old, _ := findContext(config, def.Command, name)
	ctx := contextstore.Context{Metadata: map[string]any{}, Secrets: map[string]secrets.SecretRef{}}
	for key, value := range old.Metadata {
		ctx.Metadata[key] = value
	}
	for key, value := range old.Secrets {
		ctx.Secrets[key] = value
	}
	cleared := map[string]bool{}
	for _, flag := range clear {
		found := ""
		for key, field := range def.Fields {
			if field.FlagName(key) == flag {
				found = key
				break
			}
		}
		if found == "" {
			return fmt.Errorf("unknown field to clear; see configure --help")
		}
		if cmd.Flags().Changed(flag) {
			return fmt.Errorf("cannot set and clear --%s together", flag)
		}
		delete(ctx.Metadata, found)
		delete(ctx.Secrets, found)
		cleared[found] = true
	}
	interactive := isInteractive(cmd)
	if env.Interactive != nil {
		interactive = env.Interactive()
	}
	// A new URL replaces the previous connection, rather than inheriting its identity.
	// The stored URL is normally a secret, so it is compared through the secret store.
	replacing := map[string]bool{}
	if c := def.Connection; c != nil && cmd.Flags().Changed(def.Fields[c.URI].FlagName(c.URI)) {
		newURL, _ := cmd.Flags().GetString(def.Fields[c.URI].FlagName(c.URI))
		// Legacy Contexts kept the URL in plaintext metadata.
		oldURL, _ := old.Metadata[c.URI].(string)
		if ref, ok := old.Secrets[c.URI]; ok {
			oldURL, _ = env.Secrets.Get(ref)
		}
		if newURL != oldURL {
			for _, name := range c.MappedFields() {
				replacing[name] = true
			}
		}
	}
	values := map[string]any{}
	supplied := map[string]bool{}
	for _, key := range def.FieldNames() {
		field := def.Fields[key]
		flag := field.FlagName(key)
		supplied[key] = cmd.Flags().Changed(flag) || cleared[key]
		if field.Secret {
			if ref, ok := ctx.Secrets[key]; ok && !replacing[key] {
				value, getErr := env.Secrets.Get(ref)
				if getErr != nil || value == "" {
					if !supplied[key] && !interactive {
						return fmt.Errorf("secret %s is unavailable; pass --%s to repair it", key, flag)
					}
				} else {
					values[key] = value
				}
			}
		} else {
			values[key] = ctx.Metadata[key]
		}
		if cmd.Flags().Changed(flag) {
			values[key], _ = cmd.Flags().GetString(flag)
		}
	}
	for key := range replacing {
		if !supplied[key] {
			delete(values, key)
		}
	}
	// Explicit individual fields can edit a stored canonical URL when lossless.
	editsFields := false
	if c := def.Connection; c != nil {
		for _, key := range c.MappedFields() {
			editsFields = editsFields || cmd.Flags().Changed(def.Fields[key].FlagName(key))
		}
	}
	if c := def.Connection; c != nil && !supplied[c.URI] && connectors.Present(values[c.URI]) && editsFields {
		if err := def.CanEditConnectionFields(values); err != nil {
			return err
		}
		effective, err := def.ResolveConnection(values)
		if err != nil {
			return err
		}
		for key, value := range effective {
			if !supplied[key] {
				values[key] = value
			}
		}
		delete(values, c.URI)
	}
	if interactive {
		if err := runContextWizard(cmd, env, def, values, supplied); err != nil {
			return err
		}
	}
	if err := def.ValidateConnectionInput(values, supplied); err != nil {
		return err
	}
	values, err = def.NormalizeConnection(values)
	if err != nil {
		return err
	}
	newSecrets := map[string]string{}
	for _, key := range def.FieldNames() {
		field := def.Fields[key]
		value, valueErr := field.Value(values[key])
		if valueErr != nil {
			return fmt.Errorf("invalid --%s: %w", field.FlagName(key), valueErr)
		}
		if value == nil && field.Required {
			return fmt.Errorf("missing required field %s; pass --%s or run cloak %s context configure %s in an interactive terminal", key, field.FlagName(key), def.Command, name)
		}
		delete(ctx.Metadata, key)
		if field.Secret && value != nil {
			if ref, ok := ctx.Secrets[key]; ok {
				if oldValue, e := env.Secrets.Get(ref); e == nil && oldValue == value {
					continue
				}
			}
			newSecrets[key] = value.(string)
		} else if value != nil {
			ctx.Metadata[key] = value
		}
		delete(ctx.Secrets, key)
	}
	created := []secrets.SecretRef{}
	rollback := func() {
		for _, ref := range created {
			_ = env.Secrets.Delete(ref)
		}
	}
	for _, key := range def.FieldNames() {
		value, ok := newSecrets[key]
		if !ok {
			continue
		}
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			rollback()
			return err
		}
		ref := secrets.NewRef(def.Command, name, key+"/"+hex.EncodeToString(nonce[:]))
		created = append(created, ref)
		if err = env.Secrets.Set(ref, value); err != nil {
			rollback()
			return fmt.Errorf("could not store secret %s", key)
		}
		ctx.Secrets[key] = ref
	}
	if config.ManagedCLIs == nil {
		config.ManagedCLIs = map[string]contextstore.ManagedCLIConfig{}
	}
	managed := config.ManagedCLIs[def.Command]
	if managed.Contexts == nil {
		managed.Contexts = map[string]contextstore.Context{}
	}
	managed.Contexts[name] = ctx
	config.ManagedCLIs[def.Command] = managed
	if err = env.Store.WriteConfig(config); err != nil {
		rollback()
		return err
	}
	deleteOldSecrets(cmd.ErrOrStderr(), env.Secrets, old, ctx)
	fmt.Fprintf(cmd.OutOrStdout(), "configured context %s for %s\n", name, def.Command)
	return nil
}

// Text prompts must not buffer ahead into the next (possibly secret) answer.
func readPromptLine(reader io.Reader) (string, error) {
	var line strings.Builder
	var next [1]byte
	for {
		if _, err := io.ReadFull(reader, next[:]); err != nil {
			return "", err
		}
		if next[0] == '\n' {
			return strings.TrimSuffix(line.String(), "\r"), nil
		}
		line.WriteByte(next[0])
	}
}

func isInteractive(cmd *cobra.Command) bool {
	input, ok := cmd.InOrStdin().(*os.File)
	if !ok {
		return false
	}
	output, ok := cmd.ErrOrStderr().(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(input.Fd())) && term.IsTerminal(int(output.Fd()))
}
