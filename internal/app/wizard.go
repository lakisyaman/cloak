package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/lakisyaman/cloak/internal/connectors"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// WizardQuestion is the terminal boundary; tests can supply answers without a TTY.
// Secret values are never included in Initial or Description.
type WizardQuestion struct {
	Field, Title, Description, Initial string
	Secret                             bool
	CanBack                            bool
	// CanClear marks a prefilled optional value that an empty answer removes.
	CanClear bool
	Options  []connectors.WizardOption
	Validate func(string) error
}

// ErrWizardBack navigates within the draft and is distinct from cancellation.
var ErrWizardBack = errors.New("previous wizard question")

func askWizard(cmd *cobra.Command, env CommandEnv, q WizardQuestion) (string, error) {
	if env.Prompt != nil {
		return env.Prompt(q)
	}
	if os.Getenv("TERM") == "dumb" {
		return askPlainWizard(cmd, q)
	}
	value := q.Initial
	back := false
	var field huh.Field
	if len(q.Options) > 0 {
		options := make([]huh.Option[string], 0, len(q.Options))
		for _, o := range q.Options {
			options = append(options, huh.NewOption(o.Label, o.Value))
		}
		field = huh.NewSelect[string]().Title(q.Title).Description(q.Description).Options(options...).Value(&value)
	} else {
		input := huh.NewInput().Title(q.Title).Description(q.Description).Value(&value).Password(q.Secret)
		if q.Validate != nil {
			input.Validate(q.Validate)
		}
		field = input
	}
	form := huh.NewForm(huh.NewGroup(field)).WithAccessible(false).WithInput(cmd.InOrStdin()).WithOutput(cmd.ErrOrStderr())
	if q.CanBack {
		keymap := huh.NewDefaultKeyMap()
		keymap.Quit.SetKeys("ctrl+c", "esc")
		keymap.Input.Submit.SetHelp("enter", "submit • esc back")
		keymap.Select.Submit.SetHelp("enter", "submit • esc back")
		form.WithKeyMap(keymap)
		// Handle Back before field validation, including empty required inputs.
		form.WithProgramOptions(tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
			if key, ok := msg.(tea.KeyPressMsg); ok && key.String() == "esc" {
				// Let Huh process Esc as a quit key so it renders an empty final
				// frame. Quitting Bubble Tea directly leaves the old question visible.
				back = true
			}
			if _, ok := msg.(tea.InterruptMsg); ok && back {
				// Huh has cleared its view. Exit gracefully so Bubble Tea flushes
				// that empty frame instead of skipping its final render.
				return tea.Quit()
			}
			return msg
		}), tea.WithInput(cmd.InOrStdin()), tea.WithOutput(cmd.ErrOrStderr()))
	}
	err := form.Run()
	if back {
		return value, ErrWizardBack
	}
	if err == nil && form.State != huh.StateCompleted {
		err = fmt.Errorf("prompt interrupted")
	}
	return value, err
}

func runContextWizard(cmd *cobra.Command, env CommandEnv, d *connectors.Definition, values map[string]any, supplied map[string]bool) error {
	steps := []connectors.WizardStep{}
	if d.Wizard != nil {
		steps = d.Wizard.Steps
	} else {
		for _, name := range d.FieldNames() {
			steps = append(steps, connectors.WizardStep{Prompts: []connectors.WizardPrompt{{Field: name}}})
		}
	}
	interrupted := func() error { return fmt.Errorf("Context Wizard interrupted; no changes saved") }
	type position struct{ step, prompt int }
	var history []position
	stepIndex, promptIndex := 0, -1
	revisit := false
	answers := map[string]string{}
	ask := func(q WizardQuestion) (string, error) {
		q.CanBack = len(history) > 0
		answer, err := askWizard(cmd, env, q)
		if err == nil {
			history = append(history, position{stepIndex, promptIndex})
		}
		return answer, err
	}
	goBack := func() bool {
		if len(history) == 0 {
			return false
		}
		previous := history[len(history)-1]
		history = history[:len(history)-1]
		stepIndex, promptIndex = previous.step, previous.prompt
		// Answers from later branches must not influence reevaluated conditions.
		for i := stepIndex + 1; i < len(steps); i++ {
			delete(answers, steps[i].ID)
		}
		revisit = true
		return true
	}
wizardLoop:
	for {
		for ; stepIndex < len(steps); stepIndex++ {
			step := steps[stepIndex]
			effective, err := d.ResolveConnection(values)
			if err != nil {
				effective = values
			}
			if promptIndex < 0 && !revisit && !step.When.Matches(answers, effective) {
				continue
			}
			revisit = false
			if len(step.Select) > 0 {
				initial := step.Select[0].Value
				inferred := ""
				if c := d.Connection; c != nil {
					input := "manual"
					if connectors.Present(values[c.URI]) {
						input = "url"
					}
					for _, o := range step.Select {
						if o.Input == input {
							initial = o.Value
						}
					}
					if supplied[c.URI] && connectors.Present(values[c.URI]) {
						inferred = "url"
					} else {
						if name := c.Components["host"]; supplied[name] && connectors.Present(values[name]) {
							inferred = "manual"
						}
					}
				}
				if previous := answers[step.ID]; previous != "" {
					initial = previous
				}
				choice := ""
				for _, o := range step.Select {
					if inferred != "" && o.Input == inferred {
						choice = o.Value
					}
				}
				if choice == "" {
					choice, err = ask(WizardQuestion{Field: step.ID, Title: step.Title, Initial: initial, Options: step.Select})
					if errors.Is(err, ErrWizardBack) && goBack() {
						continue wizardLoop
					}
					if err != nil {
						return interrupted()
					}
				}
				found := false
				for _, o := range step.Select {
					if o.Value != choice {
						continue
					}
					found = true
					if o.Input == "manual" && d.Connection != nil && connectors.Present(values[d.Connection.URI]) {
						// Prefill from the URL only when no URL-only option would be lost.
						// Otherwise the fields start empty; the review shows the result.
						if d.CanEditConnectionFields(values) == nil {
							for k, v := range effective {
								// A value that a flag supplied or cleared stays as it is.
								if !supplied[k] {
									values[k] = v
								}
							}
						} else {
							for _, name := range d.Connection.MappedFields() {
								if !supplied[name] {
									delete(values, name)
								}
							}
						}
						delete(values, d.Connection.URI)
					}
				}
				if !found {
					return fmt.Errorf("invalid Context Wizard choice")
				}
				answers[step.ID] = choice
			}
			for i := max(0, promptIndex); i < len(step.Prompts); i++ {
				promptIndex = i
				p := step.Prompts[i]
				if supplied[p.Field] {
					continue
				}
				f := d.Fields[p.Field]
				label := p.Label
				if label == "" {
					label = f.FlagName(p.Field)
				}
				initial := ""
				description := p.Help
				// An explicitly prompted URL or host cannot be empty.
				required := f.Required || d.Connection != nil && (p.Field == d.Connection.URI || p.Field == d.Connection.Components["host"])
				if connectors.Present(values[p.Field]) {
					if f.Secret {
						description += " Stored; leave empty to keep."
						if !required {
							description += fmt.Sprintf(" To remove it, cancel and use --clear %s.", f.FlagName(p.Field))
						}
					} else {
						initial = fmt.Sprint(values[p.Field])
					}
				} else if p.Default != nil {
					initial = fmt.Sprint(p.Default)
				}
				validate := func(raw string) error {
					if raw == "" && f.Secret && connectors.Present(values[p.Field]) {
						return nil
					}
					v, err := f.Value(raw)
					if err != nil {
						return err
					}
					if v == nil && required {
						return fmt.Errorf("a value is required")
					}
					if c := d.Connection; c != nil && p.Field == c.URI && v != nil {
						_, err = d.ResolveConnection(map[string]any{c.URI: v})
						return err
					}
					if c := d.Connection; c != nil && c.Mode == "uri" && p.Field == c.Components["password"] && v != nil && !connectors.Present(values[c.Components["username"]]) {
						return fmt.Errorf("a password needs a username")
					}
					return nil
				}
				answer, err := ask(WizardQuestion{Field: p.Field, Title: label, Description: strings.TrimSpace(description), Initial: initial, Secret: f.Secret, CanClear: initial != "" && !required, Validate: validate})
				if errors.Is(err, ErrWizardBack) && goBack() {
					continue wizardLoop
				}
				if err != nil {
					return interrupted()
				}
				if err = validate(answer); err != nil {
					return err
				}
				if answer == "" && !f.Secret {
					// The prompt starts with the current value, so an empty answer removes it.
					delete(values, p.Field)
					if c := d.Connection; c != nil && c.Mode == "uri" && p.Field == c.Components["username"] && !supplied[c.Components["password"]] {
						// A composed URL cannot hold a password without a username.
						delete(values, c.Components["password"])
					}
				}
				if answer != "" {
					if c := d.Connection; c != nil && p.Field == c.URI && answer != values[c.URI] {
						for _, name := range c.MappedFields() {
							if !supplied[name] {
								delete(values, name)
							}
						}
					}
					values[p.Field] = answer
				}
			}
			promptIndex = -1
		}
		if err := d.ValidateConnectionInput(values, supplied); err != nil {
			return err
		}
		normalized, err := d.NormalizeConnection(values)
		if err != nil {
			return err
		}
		for _, name := range d.FieldNames() {
			f := d.Fields[name]
			v, e := f.Value(normalized[name])
			if e != nil {
				return fmt.Errorf("invalid field %s: %w", name, e)
			}
			if f.Required && v == nil {
				return fmt.Errorf("missing required field %s", name)
			}
		}
		effective, err := d.ResolveConnection(normalized)
		if err != nil {
			return err
		}
		lines := []string{}
		for _, name := range d.FieldNames() {
			if !connectors.Present(effective[name]) {
				continue
			}
			display := "<set>"
			if !d.Fields[name].Secret {
				display = fmt.Sprint(effective[name])
			}
			lines = append(lines, fmt.Sprintf("%s: %s", d.Fields[name].FlagName(name), display))
		}
		action, err := ask(WizardQuestion{Field: "review", Title: "Review Context", Description: strings.Join(lines, "\n"), Initial: "save", Options: []connectors.WizardOption{{Value: "save", Label: "Save Context"}, {Value: "edit", Label: "Edit answers"}, {Value: "cancel", Label: "Cancel"}}})
		if errors.Is(err, ErrWizardBack) && goBack() {
			continue wizardLoop
		}
		if err != nil {
			return interrupted()
		}
		switch action {
		case "save":
			return nil
		case "edit":
			stepIndex, promptIndex = 0, -1
			history = nil
			answers = map[string]string{}
			continue
		case "cancel":
			return interrupted()
		default:
			return fmt.Errorf("invalid Context Wizard action")
		}
	}
}

// The line-oriented renderer handles dumb terminals without swallowing EOF or
// secret-read errors. It deliberately uses the same questions and validators.
func askPlainWizard(cmd *cobra.Command, q WizardQuestion) (string, error) {
	for {
		fmt.Fprintln(cmd.ErrOrStderr(), q.Title)
		if q.Description != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), q.Description)
		}
		for _, o := range q.Options {
			fmt.Fprintf(cmd.ErrOrStderr(), "  %s: %s\n", o.Value, o.Label)
		}
		if q.CanBack {
			fmt.Fprintln(cmd.ErrOrStderr(), "  /back: Back")
		}
		if q.CanClear {
			fmt.Fprintln(cmd.ErrOrStderr(), "  /clear: Leave this value empty")
		}
		if q.Initial != "" {
			fmt.Fprintf(cmd.ErrOrStderr(), "[%s] ", q.Initial)
		}
		fmt.Fprint(cmd.ErrOrStderr(), "> ")
		var value string
		var err error
		if q.Secret {
			file, ok := cmd.InOrStdin().(*os.File)
			if !ok {
				return "", fmt.Errorf("secret prompt requires a terminal")
			}
			value, err = readTerminalSecret(file)
			fmt.Fprintln(cmd.ErrOrStderr())
		} else {
			value, err = readPromptLine(cmd.InOrStdin())
		}
		if err != nil {
			return "", err
		}
		if strings.ContainsAny(value, "\x03\x04") {
			return "", fmt.Errorf("prompt interrupted")
		}
		if q.CanBack && value == "/back" {
			return "", ErrWizardBack
		}
		if q.CanClear && value == "/clear" {
			return "", nil
		}
		if value == "" {
			value = q.Initial
		}
		if len(q.Options) > 0 {
			found := false
			for _, o := range q.Options {
				if o.Value == value {
					found = true
				}
			}
			if !found {
				fmt.Fprintln(cmd.ErrOrStderr(), "Choose one of the listed values.")
				continue
			}
		}
		if q.Validate != nil {
			if err := q.Validate(value); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), err)
				continue
			}
		}
		return value, nil
	}
}

func readTerminalSecret(file *os.File) (string, error) {
	state, err := term.MakeRaw(int(file.Fd()))
	if err != nil {
		return "", err
	}
	defer term.Restore(int(file.Fd()), state)
	// In raw mode Ctrl-C is handled by ReadPassword as cancellation, allowing
	// the deferred restoration to run before returning to the shell.
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{promptReader{file}, io.Discard}, "")
	return terminal.ReadPassword("")
}

// promptReader reads one byte at a time so a secret read cannot consume the next answer.
type promptReader struct{ io.Reader }

func (r promptReader) Read(buf []byte) (int, error) {
	if len(buf) > 1 {
		buf = buf[:1]
	}
	return r.Reader.Read(buf)
}
