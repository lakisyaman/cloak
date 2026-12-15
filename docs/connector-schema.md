# Connector schema, version 1

Connector definitions are single YAML documents. Unknown keys, duplicate keys, unsupported versions, and ambiguous repeated bindings are errors. No scripts or executable hooks are accepted. See the complete [Redis](../registry/redis-cli.yaml), [PostgreSQL](../registry/psql.yaml), and [MongoDB](../registry/mongosh.yaml) definitions.

```yaml
version: 1
command: acme-cli
description: Example client
parsing:
  shortOptions: true
  stopAtFirstPositional: true
  valueFlags: ["--output"]
passthrough:
  flags: ["--connection-uri"]
fields:
  endpoint:
    type: string
    required: true
    onInput: passthrough
    input:
      flags: ["--endpoint"]
      env: [ACME_ENDPOINT]
    inject: {env: ACME_ENDPOINT}
  token:
    type: string
    secret: true
    onInput: passthrough
    input: {env: [ACME_TOKEN]}
    inject: {env: ACME_TOKEN}
  namespace:
    type: string
    onInput: override
    input: {flags: ["-n", "--namespace"]}
    inject: {flag: "--namespace"}
  insecure:
    type: boolean
    onInput: override
    input: {flags: ["--insecure"]}
    inject: {flag: "--insecure"}
```

Install with `cloak connector add ./acme-cli.yaml`, configure with `cloak acme-cli context configure production`, and select with `cloak acme-cli context switch production`.

## Top-level properties

| Property | Meaning |
| --- | --- |
| `version` | Required integer, currently `1`. |
| `command` | Executable basename and Connector identity; letters, digits, `.`, `_`, `-`, with an alphanumeric first character, at most 100 characters. Cloak management names are reserved. |
| `description` | Optional description. |
| `fields` | Required nonempty mapping from stable field names to field definitions. Names start with a letter and otherwise contain letters or digits. Existing Contexts are keyed by these names. |
| `passthrough` | Optional input selectors that skip the entire Context without storing a corresponding field. |
| `parsing` | Optional native parser hints described below. |
| `connection` | Optional URL import/composition rules, independent of the Context Wizard. |
| `wizard` | Optional ordered interactive steps and conditions. |

## Fields

| Property | Meaning |
| --- | --- |
| `type` | Required: `string`, `integer` (signed 64-bit), `number` (finite float64), or `boolean`. |
| `required` | Defaults to false. Requires a nonempty value during configuration and when Activation uses this field. False is a valid boolean value. |
| `secret` | Defaults to false. True requires a string and stores the value in the OS keyring. Never put literal secrets in a definition. |
| `configureFlag` | Optional lowercase flag name; defaults to the lowercase field name. Use e.g. `default-database` for `defaultDatabase`. |
| `input` | Optional native flag, environment, or positional selectors. |
| `onInput` | Required when input selectors exist: `passthrough` or `override`. No conditions or roles. |
| `inject` | Optional single flag, environment, or positional binding. A field may omit it when used by another field's URI transformation. |
| `uri` | Optional URI validation and default-path rule for string fields. |

Secret fields are never copied from old plaintext metadata during Activation. If a schema changes a field's secret classification, explicitly reconfigure it. Unknown retained fields are ignored by Activation and preserved by configuration; Context inspection hides fields that the installed schema cannot classify.

Types are checked without echoing invalid values. Integer/number/boolean configuration strings are converted to their scalar types. Empty values mean absent; required fields reject absence. Boolean strings are exactly `true` or `false`.

## Inputs and precedence

`input` and top-level `passthrough` accept `flags: ["-h", "--host"]`, `flagValues: [{flag: "-d", prefixes: ["postgres://"], contains: ["="]}]`, `env: [PGHOST]`, and `positionals: [{index: 0}]`. Positional indices start at zero after removing parsed options and their values. Optional `prefixes` and `contains` lists on a positional select it only when its value starts with or contains one of the strings, as used to recognize a MongoDB URI. A `flagValues` entry needs at least one of the lists and matches when any value of that flag does; the flag consumes a value for parsing purposes and cannot be a boolean field flag. A value-matched positional or flag may repeat one plain selector for the same position or flag (see [ADR 0023](adr/0023-select-connection-strings-by-value.md)).

All selectors are alternatives. Presence of a declared flag is enough to match, including a missing native value; the Real Command still receives the original arguments and determines native syntax validity. Environment selectors match nonempty variables. A passthrough match anywhere wins over overrides and bypasses all Context access. An override suppresses validation, secret lookup, and injection for that field; it never rewrites the caller's value.

For example, psql's `-d`, `--dbname`, and database operand override only the default database, while a top-level passthrough value selector skips the Context when the same input holds a `postgres://` URI or a `key=value` connection string. There is no `passthroughWhen`, `role`, or `takesValue` property.

## Parsing hints

- `valueFlags` lists native options unrelated to fields that consume one following value, such as psql's `-c` and `--command`. This prevents command text or filenames from being mistaken for a database operand. Field flags derive value consumption from their scalar type; top-level passthrough flags consume a value for parsing purposes.
- `shortOptions: true` enables bundles and attached values (`-Atc 'select 1'`, `-danalytics`). A value-taking short flag consumes the bundle's remaining characters or the next argument.
- `stopAtFirstPositional: true` treats everything after the first operand as command data, as needed for Redis command payloads. Default false allows native options after operands, as in psql.

Equals forms are recognized. `--` ends option scanning. A lone `-` is a stdin marker. Unknown flags remain untouched and do not alone skip Activation, but unknown value-taking options can confuse positional detection. Connector authors should keep parser hints and connection input selectors current.

## Injection

Use exactly one of `inject: {flag: "--host"}`, `inject: {env: PGHOST}`, or `inject: {positional: true}`. Only one field can inject a positional argument. Repeated injection destinations are rejected. Positional output precedes flag output; flags are ordered by field name; caller arguments follow unchanged. Environment injection replaces the matching child variable.

Boolean fields may inject only flags: true emits the flag alone; false or absence emits nothing. Other scalar fields emit the flag followed by a separate value, or their scalar string as an environment/positional value. Cloak never invokes a shell to expand values.

## URI rule

```yaml
uri:
  type: string
  required: true
  secret: true
  inject: {positional: true}
  uri:
    schemes: [mongodb, mongodb+srv]
    defaultPathFrom: defaultDatabase
```

`schemes` is a required nonempty allowlist. `defaultPathFrom` optionally names another non-secret string field. When the URI has no path and the referenced field has a value, Cloak adds that value as an escaped path segment. Existing paths and queries win; authorities containing multiple hosts and embedded credentials are preserved. URIs containing passwords require a secret field. This operation is deliberately small and does not validate every backend-specific URI constraint.

## Contributing and distribution

Add `<command>.yaml` to `registry/`, then add behavioral coverage for its native connection inputs and required capabilities. The test suite validates every registry YAML file and its filename/command identity. Existing capabilities need no runtime implementation or binary rebuild. A new vocabulary feature requires a compatible Cloak version; unsupported schema versions fail before installation.

Only the explicitly requested definition is downloaded. Add/update save an independent private snapshot with source provenance. Editing a source file or the repository has no effect until `cloak connector update <cli>` succeeds. Definitions are not bundled into releases.

## Connection configuration and Context Wizard

`connection` defines URL import/composition independently of interactive prompts. `wizard` defines presentation. Flags and the Context Wizard use the same connection rules; wizard answers such as an input-method choice are never persisted. These are optional version-1 extensions. Older binaries reject these keys and must be upgraded before installing definitions that use them.

```yaml
connection:
  uri: uri
  mode: fields
  components:
    host: host
    port: port
    username: username
    password: password
    database: defaultDatabase
  query:
    sslmode: sslmode
wizard:
  steps:
    - id: method
      title: How do you want to connect?
      select:
        - {value: url, label: Connection URL, input: url}
        - {value: manual, label: Individual fields, input: manual}
    - when: {answer: method, equals: url}
      prompts:
        - {field: uri, label: Connection URL}
    - when: {answer: method, equals: manual}
      prompts:
        - {field: host, label: Host}
        - {field: port, label: Port, default: 5432}
        - {field: username, label: Username}
        - {field: password, label: Password}
    - when: {any: [{answer: method, equals: manual}, {field: defaultDatabase, missing: true}]}
      prompts:
        - {field: defaultDatabase, label: Default database}
```

The example references entries in `fields`; it does not replace their definitions. The URI field must be a secret string with a `uri.schemes` allowlist. `components` maps URL component names to field names. Host is mandatory; the other mappings are optional. Port maps to an integer field; password maps to a secret string. `query` maps supported URL query keys to fields. A query value takes precedence over the corresponding URL component. Mapped query keys must occur at most once. In `fields` mode a `+` in a query value is a literal character, as in libpq. URL decoding and scalar validation happen before saving, with value-free errors. A URL may omit its host only when a mapped query key supplies it, as in `postgresql:///db?host=/var/run/postgresql`.

Connection modes:

- `fields` imports a URL into its mapped fields and discards the URL. The URI field cannot have an injection binding. This is used for PostgreSQL so Scope Selection and Transport Options continue to override individual native fields. Unmapped URL options and multi-host URLs containing ports are rejected instead of silently losing information. Add explicit query/field mappings to support additional options.
- `uri` preserves a supplied URL, including unmapped options and multi-host/SRV authorities. The URI field must have an injection binding. Individual fields are composed into a single secret URL using the first allowed scheme. Embedded components are not also stored as independent fields. Supplemental values absent from the URL can remain in their ordinary fields, such as a Default Database used by `defaultPathFrom`. This is used for MongoDB.

A newly entered URL replaces the previous connection's mapped values. Flags supplied in the same command can supplement missing components; a flag that contradicts an embedded value fails. `--clear` cannot remove an embedded component; edit the URL instead. Supplying an individual connection field such as `--host` or `--port` without `--uri` switches a stored URL to individual-field editing when that conversion is lossless. Supplying the stored URL again keeps its supplemental fields. Changing SRV or multi-host URLs, or URLs with options unavailable as fields, requires editing the URL. This avoids changing their native connection semantics.

A Context Wizard consists of ordered steps. Each step contains either `select` or `prompts`. Select steps require unique `id` values and choices with `value` and `label`. Optional `input: url` and `input: manual` choices select the connection entry method. A URL flag infers the URL method; a host flag infers individual fields. Otherwise the user chooses. Selecting individual fields decodes an existing URL when lossless; otherwise the fields start empty.

Prompts reference fields using `field` and optionally supply `label`, `help`, and `default`. Types, required annotations, secret masking, and validation come from the field definitions. Secret defaults are forbidden. An explicitly prompted connection URL or host cannot be empty. Prompt defaults apply only to missing values in the Context Wizard; they do not change non-interactive configuration. Fields supplied or cleared by flags are not prompted. Each prompt starts with the current value, so an empty answer removes an optional value. A stored secret is never shown: an empty answer keeps it, and `--clear` removes it.

A step's optional `when` condition supports exactly one of:

- `{answer: method, equals: url}` compares an earlier select answer.
- `{field: defaultDatabase, missing: true}` checks resolved connection values, including URL components.
- `{field: tls, equals: "true"}` compares a non-secret scalar as a string.
- `{all: [condition, condition]}` or `{any: [condition, condition]}` combines conditions, with a maximum nesting depth of 16.

Scalar conditions require exactly one of `equals` or `missing`. Secret fields allow presence checks only. Missing references, later answer references, malformed conditions, and unknown keys are errors. There are no executable hooks or expressions.

The runner uses Huh terminal prompts and includes a final masked review with Save, Edit answers, and Cancel. Enter validates and submits each answer immediately. Every question after the first shows an `esc back` footer hint, including the review. Esc returns without validating unfinished input; there is no separate Continue/Back selector. Back returns to the previous displayed question, preserves submitted draft answers, and skips fields supplied by flags or hidden by conditions. Returning to the connection-method choice allows changing branches. `TERM=dumb` uses a line-oriented renderer with the same questions and validation; enter `/back` to return to the previous question and `/clear` to remove a prefilled optional value; an empty line accepts the prefilled value. No Context values or new Secret Material are saved until review completes and configuration validates. EOF or cancellation discards the draft. Definitions without `wizard` receive a generic form in field-name order.

The Default Database remains optional. The registry Context Wizards ask for it with the individual fields, or when a URL does not contain it, and allow leaving it empty to use the Real Command's native default. Configuration does not contact the database server or verify that a database exists.
