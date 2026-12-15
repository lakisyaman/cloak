package connectors

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Connection describes URL import and composition independently of terminal UI.
// Fields mode imports a URL into native scalar fields. URI mode stores one URL.
type Connection struct {
	URI        string            `yaml:"uri"`
	Mode       string            `yaml:"mode"`
	Components map[string]string `yaml:"components"`
	Query      map[string]string `yaml:"query,omitempty"`
}

type Wizard struct {
	Steps []WizardStep `yaml:"steps"`
}
type WizardStep struct {
	ID      string         `yaml:"id,omitempty"`
	Title   string         `yaml:"title,omitempty"`
	Select  []WizardOption `yaml:"select,omitempty"`
	When    *Condition     `yaml:"when,omitempty"`
	Prompts []WizardPrompt `yaml:"prompts,omitempty"`
}
type WizardOption struct {
	Value string `yaml:"value"`
	Label string `yaml:"label"`
	// Input chooses a connection entry method; the answer itself is not persisted.
	Input string `yaml:"input,omitempty"`
}
type WizardPrompt struct {
	Field   string `yaml:"field"`
	Label   string `yaml:"label,omitempty"`
	Help    string `yaml:"help,omitempty"`
	Default any    `yaml:"default,omitempty"`
}
type Condition struct {
	Answer  string      `yaml:"answer,omitempty"`
	Field   string      `yaml:"field,omitempty"`
	Equals  *string     `yaml:"equals,omitempty"`
	Missing *bool       `yaml:"missing,omitempty"`
	All     []Condition `yaml:"all,omitempty"`
	Any     []Condition `yaml:"any,omitempty"`
}

func Present(v any) bool {
	if v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return s != ""
	}
	return true
}
func (c *Condition) Matches(answers map[string]string, values map[string]any) bool {
	if c == nil {
		return true
	}
	if len(c.All) > 0 {
		for i := range c.All {
			if !c.All[i].Matches(answers, values) {
				return false
			}
		}
		return true
	}
	if len(c.Any) > 0 {
		for i := range c.Any {
			if c.Any[i].Matches(answers, values) {
				return true
			}
		}
		return false
	}
	var v any
	if c.Answer != "" {
		v = answers[c.Answer]
	} else {
		v = values[c.Field]
	}
	if c.Missing != nil {
		return !Present(v) == *c.Missing
	}
	return c.Equals != nil && fmt.Sprint(v) == *c.Equals
}

func (d *Definition) validateConfiguration() error {
	if c := d.Connection; c != nil {
		f, ok := d.Fields[c.URI]
		if !ok || !f.Secret || f.URI == nil || (c.Mode != "uri" && c.Mode != "fields") {
			return fmt.Errorf("connection needs a secret URI field and mode uri or fields")
		}
		if c.Mode == "fields" && (f.Inject != (Injection{}) || f.Required) {
			return fmt.Errorf("imported connection URI cannot inject or be required")
		}
		if c.Mode == "uri" && f.Inject == (Injection{}) {
			return fmt.Errorf("stored connection URI must inject")
		}
		seen := map[string]bool{}
		for component, name := range c.Components {
			if component != "host" && component != "port" && component != "username" && component != "password" && component != "database" {
				return fmt.Errorf("unsupported connection component")
			}
			if err := d.validateMapping(name, c.URI, seen); err != nil {
				return err
			}
			target := d.Fields[name]
			if component == "password" && !target.Secret {
				return fmt.Errorf("connection password must be secret")
			}
			if component == "port" && target.Type != "integer" {
				return fmt.Errorf("connection port must be integer")
			}
			if component != "port" && target.Type != "string" {
				return fmt.Errorf("connection component must be string")
			}
		}
		if c.Components["host"] == "" {
			return fmt.Errorf("connection must map host")
		}
		if c.Mode == "uri" {
			for _, name := range c.MappedFields() {
				if d.Fields[name].Required {
					return fmt.Errorf("URI components cannot be independently required")
				}
			}
		}
		seen = map[string]bool{}
		for key, name := range c.Query {
			if key == "" {
				return fmt.Errorf("empty connection query key")
			}
			if err := d.validateMapping(name, c.URI, seen); err != nil {
				return err
			}
		}
	}
	if d.Wizard == nil {
		return nil
	}
	if len(d.Wizard.Steps) == 0 {
		return fmt.Errorf("wizard needs steps")
	}
	answers := map[string]bool{}
	for _, s := range d.Wizard.Steps {
		if err := d.validateCondition(s.When, answers, 0); err != nil {
			return err
		}
		if (len(s.Select) == 0) == (len(s.Prompts) == 0) {
			return fmt.Errorf("wizard step needs either select or prompts")
		}
		if len(s.Select) > 0 {
			if !fieldPattern.MatchString(s.ID) || answers[s.ID] {
				return fmt.Errorf("wizard select needs a unique id")
			}
			choices := map[string]bool{}
			for _, o := range s.Select {
				if o.Value == "" || o.Label == "" || choices[o.Value] {
					return fmt.Errorf("invalid wizard option")
				}
				choices[o.Value] = true
				if o.Input != "" && (d.Connection == nil || o.Input != "url" && o.Input != "manual") {
					return fmt.Errorf("invalid wizard connection input")
				}
			}
			answers[s.ID] = true
		} else if s.ID != "" {
			return fmt.Errorf("only wizard selects have ids")
		}
		for _, p := range s.Prompts {
			f, ok := d.Fields[p.Field]
			if !ok {
				return fmt.Errorf("wizard references unknown field")
			}
			if p.Default != nil {
				if f.Secret {
					return fmt.Errorf("wizard cannot declare secret defaults")
				}
				if _, err := f.Value(p.Default); err != nil {
					return fmt.Errorf("invalid wizard default")
				}
			}
		}
	}
	return nil
}
func (d *Definition) validateMapping(name, source string, seen map[string]bool) error {
	if _, ok := d.Fields[name]; !ok || name == source || seen[name] {
		return fmt.Errorf("invalid or repeated connection mapping")
	}
	seen[name] = true
	return nil
}
func (d *Definition) validateCondition(c *Condition, answers map[string]bool, depth int) error {
	if c == nil {
		return nil
	}
	if depth > 16 {
		return fmt.Errorf("wizard condition too deeply nested")
	}
	n := 0
	if c.Answer != "" {
		n++
		if !answers[c.Answer] {
			return fmt.Errorf("wizard condition references an unknown or later answer")
		}
	}
	if c.Field != "" {
		n++
		if _, ok := d.Fields[c.Field]; !ok {
			return fmt.Errorf("wizard condition references unknown field")
		}
		if d.Fields[c.Field].Secret && c.Equals != nil {
			return fmt.Errorf("secret conditions support presence only")
		}
	}
	if len(c.All) > 0 {
		n++
	}
	if len(c.Any) > 0 {
		n++
	}
	if n != 1 {
		return fmt.Errorf("wizard condition needs one source")
	}
	if len(c.All)+len(c.Any) > 0 {
		if c.Equals != nil || c.Missing != nil {
			return fmt.Errorf("compound condition cannot compare")
		}
		for _, children := range [][]Condition{c.All, c.Any} {
			for i := range children {
				if err := d.validateCondition(&children[i], answers, depth+1); err != nil {
					return err
				}
			}
		}
	} else if (c.Equals == nil) == (c.Missing == nil) {
		return fmt.Errorf("wizard condition needs equals or missing")
	}
	return nil
}

func (c *Connection) MappedFields() []string {
	var result []string
	for _, name := range c.Components {
		result = append(result, name)
	}
	for _, name := range c.Query {
		result = append(result, name)
	}
	return result
}

// hostFromQuery reports whether a URL may omit its host and set it as an option.
func (c *Connection) hostFromQuery() bool {
	for _, name := range c.Query {
		if name == c.Components["host"] {
			return true
		}
	}
	return false
}

// parseQuery decodes URL options. Fields mode follows libpq, where "+" is a
// literal character; only percent-encoding is decoded.
func (c *Connection) parseQuery(raw string) (url.Values, error) {
	if c.Mode == "fields" {
		raw = strings.ReplaceAll(raw, "+", "%2B")
	}
	return url.ParseQuery(raw)
}

// ResolveConnection returns a detached, typed view. It never copies values into storage.
func (d *Definition) ResolveConnection(values map[string]any) (map[string]any, error) {
	result := map[string]any{}
	for k, v := range values {
		result[k] = v
	}
	c := d.Connection
	if c == nil || !Present(values[c.URI]) {
		return result, nil
	}
	raw, ok := values[c.URI].(string)
	if !ok {
		return nil, fmt.Errorf("invalid connection URL")
	}
	if _, err := d.Fields[c.URI].Value(raw); err != nil {
		return nil, fmt.Errorf("invalid --%s: %w", d.Fields[c.URI].FlagName(c.URI), err)
	}
	// Parse userinfo and path with net/url, preserving multi-host authorities separately.
	scheme, rest, _ := strings.Cut(raw, "://")
	boundary := strings.IndexAny(rest, "/?")
	if boundary < 0 {
		boundary = len(rest)
	}
	authority, suffix := rest[:boundary], rest[boundary:]
	hosts := authority
	userinfo := ""
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		userinfo = authority[:at+1]
		hosts = authority[at+1:]
	}
	u, err := url.Parse(scheme + "://" + userinfo + "placeholder" + suffix)
	if err != nil || u.Fragment != "" || (hosts == "" && !c.hostFromQuery()) {
		return nil, fmt.Errorf("invalid connection URL")
	}
	parts := map[string]string{"database": strings.TrimPrefix(u.Path, "/")}
	if u.User != nil {
		parts["username"] = u.User.Username()
		parts["password"], _ = u.User.Password()
	}
	hostList, portList := []string{}, []string{}
	entries := strings.Split(hosts, ",")
	if hosts == "" {
		// A Unix-socket URL such as postgresql:///db?host=/run/postgresql.
		entries = nil
	}
	for _, entry := range entries {
		host, port := entry, ""
		if strings.HasPrefix(entry, "[") {
			end := strings.Index(entry, "]")
			if end < 0 {
				return nil, fmt.Errorf("invalid connection host")
			}
			host = entry[1:end]
			if len(entry) > end+1 {
				if entry[end+1] != ':' {
					return nil, fmt.Errorf("invalid connection host")
				}
				port = entry[end+2:]
			}
		} else if strings.Contains(entry, ":") {
			host, port, _ = strings.Cut(entry, ":")
		}
		decoded, e := url.PathUnescape(host)
		if e != nil || decoded == "" {
			return nil, fmt.Errorf("invalid connection host")
		}
		hostList = append(hostList, decoded)
		portList = append(portList, port)
	}
	parts["host"] = strings.Join(hostList, ",")
	if len(portList) == 1 {
		parts["port"] = portList[0]
	} else {
		for _, p := range portList {
			if p != "" && c.Mode == "fields" {
				return nil, fmt.Errorf("multi-host URLs with ports require individual connection fields")
			}
		}
	}
	parsedQuery, err := c.parseQuery(u.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("invalid connection URL query")
	}
	derived := map[string]string{}
	for part, name := range c.Components {
		if parts[part] != "" {
			derived[name] = parts[part]
		}
	}
	for key, items := range parsedQuery {
		name, known := c.Query[key]
		if !known {
			if c.Mode == "fields" {
				return nil, fmt.Errorf("connection URL contains an unsupported option; use supported individual fields")
			}
			continue
		}
		if len(items) != 1 {
			return nil, fmt.Errorf("connection URL contains a repeated option")
		}
		if items[0] != "" {
			derived[name] = items[0]
		}
	}
	for name, raw := range derived {
		value, e := d.Fields[name].Value(raw)
		if e != nil {
			return nil, fmt.Errorf("invalid connection field %s", name)
		}
		result[name] = value
	}
	return result, nil
}

// NormalizeConnection applies URL import, or composes one canonical secret URL.
// Call after collecting values, before validating and saving a Context.
func (d *Definition) NormalizeConnection(values map[string]any) (map[string]any, error) {
	typed := map[string]any{}
	for name, raw := range values {
		f, ok := d.Fields[name]
		if !ok {
			continue
		}
		v, err := f.Value(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid --%s: %w", f.FlagName(name), err)
		}
		typed[name] = v
	}
	values = typed
	resolved, err := d.ResolveConnection(values)
	if err != nil {
		return nil, err
	}
	c := d.Connection
	if c == nil {
		return resolved, nil
	}
	if c.Mode == "fields" {
		delete(resolved, c.URI)
		return resolved, nil
	}
	if Present(values[c.URI]) {
		// Embedded components remain owned by the URL. Keep only supplemental fields.
		embedded, err := d.ResolveConnection(map[string]any{c.URI: values[c.URI]})
		if err != nil {
			return nil, err
		}
		for _, name := range c.MappedFields() {
			if Present(embedded[name]) {
				delete(values, name)
			}
		}
		return values, nil
	}
	host := fmt.Sprint(resolved[c.Components["host"]])
	if !Present(resolved[c.Components["host"]]) {
		return values, nil
	}
	if strings.ContainsAny(host, "/?@#, \t\r\n") {
		return nil, fmt.Errorf("invalid connection host")
	}
	if p := resolved[c.Components["port"]]; Present(p) {
		host = net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprint(p))
	} else if strings.Contains(host, ":") && !strings.Contains(host, ",") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	rule := d.Fields[c.URI].URI
	raw := rule.Schemes[0] + "://"
	user, pass := resolved[c.Components["username"]], resolved[c.Components["password"]]
	if Present(pass) && !Present(user) {
		return nil, fmt.Errorf("username is required with a password")
	}
	if Present(user) {
		if Present(pass) {
			raw += url.UserPassword(fmt.Sprint(user), fmt.Sprint(pass)).String()
		} else {
			raw += url.User(fmt.Sprint(user)).String()
		}
		raw += "@"
	}
	raw += host
	if db := resolved[c.Components["database"]]; Present(db) {
		raw += "/" + url.PathEscape(fmt.Sprint(db))
	}
	q := url.Values{}
	for key, name := range c.Query {
		if Present(resolved[name]) {
			q.Set(key, fmt.Sprint(resolved[name]))
		}
	}
	if len(q) > 0 {
		raw += "?" + q.Encode()
	}
	if _, err := d.Fields[c.URI].Value(raw); err != nil {
		return nil, err
	}
	for _, name := range c.MappedFields() {
		delete(resolved, name)
	}
	resolved[c.URI] = raw
	return resolved, nil
}

// CanEditConnectionFields rejects a lossy transition from URL to individual fields.
func (d *Definition) CanEditConnectionFields(values map[string]any) error {
	c := d.Connection
	if c == nil || !Present(values[c.URI]) {
		return nil
	}
	raw, _ := values[c.URI].(string)
	// Only a preserved URL is recomposed, with the first scheme.
	scheme, _, _ := strings.Cut(raw, "://")
	if c.Mode == "uri" && scheme != d.Fields[c.URI].URI.Schemes[0] {
		return fmt.Errorf("this URL scheme requires editing the connection as a URL")
	}
	_, query, _ := strings.Cut(raw, "?")
	q, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("invalid connection URL query")
	}
	for key := range q {
		if _, ok := c.Query[key]; !ok {
			return fmt.Errorf("URL has options unavailable as individual fields; edit the URL instead")
		}
	}
	// A multi-host authority may contain a different port for each host.
	_, rest, _ := strings.Cut(raw, "://")
	authority, _, _ := strings.Cut(rest, "/")
	authority, _, _ = strings.Cut(authority, "?")
	if strings.Contains(authority, ",") {
		return fmt.Errorf("edit multi-host connections as a URL")
	}
	return nil
}

// ValidateConnectionInput prevents a flag from silently losing to an embedded value.
func (d *Definition) ValidateConnectionInput(values map[string]any, supplied map[string]bool) error {
	c := d.Connection
	if c == nil || !Present(values[c.URI]) {
		return nil
	}
	embedded, err := d.ResolveConnection(map[string]any{c.URI: values[c.URI]})
	if err != nil {
		return err
	}
	for _, name := range c.MappedFields() {
		if !supplied[name] || !Present(embedded[name]) {
			continue
		}
		v, err := d.Fields[name].Value(values[name])
		if err != nil {
			return fmt.Errorf("invalid --%s", d.Fields[name].FlagName(name))
		}
		if fmt.Sprint(v) != fmt.Sprint(embedded[name]) {
			return fmt.Errorf("--%s conflicts with --%s; edit the URL or use individual fields", d.Fields[name].FlagName(name), d.Fields[c.URI].FlagName(c.URI))
		}
	}
	return nil
}
