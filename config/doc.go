/*
Package config turns files and environment variables into the configuration
structs the rest of this module is built around, and turns them back into files
again.

Every package here with a config subpackage tags its fields the caarlos0/env
way — `env:`, `envPrefix:`, `env:",init"` — so an application composing several
of them has one big struct whose leaves are already described. None of them
declares a default in a tag: each config's defaults are applied by its
WithDefaults method, to a copy, so they hold however the config was built —
from the environment, from a file, or by hand. An application's own structs
may still use `envDefault:`, and the loader honors it.

This package is the application-agnostic place those tags get mounted onto a
value. It knows nothing about any particular configuration, and it is not itself
one of the config subpackages: nothing in it selects an implementation.

# Loading

	cfg, err := config.LoadFromYAMLFile[AppConfig](ctx, "config/production.yaml")

The LoadFrom* functions are one function over four sources — a YAML, JSON or
TOML file, a .env file, or the environment alone — and all of them finish the
same way, by overlaying environment variables onto whatever the file produced.
That ordering is the whole point of the layering: the file is what a deployment
checks in, and the environment is what a deployment overrides per replica, per
region, or per incident, including the secrets that must not be in the file.

The precedence is environment, then file, then envDefault: a set variable beats
the file, and a default fills only a field the file leaves out.
LoadFromJSONFile carries the long form.

WithPrefix scopes the overlay to one application's variables. WithOnSet reports
each assignment as it happens along with whether the value came from the
environment or from an envDefault — the difference between a setting a
deployment chose and one it inherited, which the loaded struct cannot show.

# Refusing what nothing reads

	cfg, err := config.LoadFromYAMLFile[AppConfig](ctx, path,
		config.WithPrefix("APP_"),
		config.WithStrict("APP_CONFIG_FILEPATH"),
	)

By default a setting that matches no field is ignored: a misspelled key, or one a
newer version of the application no longer has, and the process starts without
it. WithStrict makes it an error instead, one that names every such key in the
file and every such variable that carries the prefix, and shows none of their
values. The variables it is given share the prefix and are not settings.

An application should use it, with a prefix. It is not the default because a file
may be shared with something else that reads the rest of it.

# Validating

Validate is separate, and deliberately not called by the LoadFrom* functions. It
runs the ozzo ValidatableWithContext a config implements, if it implements one,
and it is a caller's line rather than a step — a config assembled from several
LoadFrom* calls is validated once it is whole, not four times on the way there.
Every config in this module validates itself with its defaults applied, so a
field left to its default is never what fails.

# Rendering

	config.RenderYAMLFiles(ctx, []config.Environment[AppConfig]{
		{Name: "production", Path: "config/production.yaml", Config: prod},
		{Name: "localdev", Path: "config/localdev.yaml", Config: localdev, Options: []config.RenderOption{
			config.WithSecretsRevealed(),
		}},
	})

The same three formats go the other way. A service whose per-environment files
are hand-maintained text has no compiler between an edit and a deployment; one
that builds those files from Go values gets the type checking and the validation
before the file exists, and the checked-in file becomes a projection of an object
rather than a second source of truth. Encoding runs through
[github.com/primandproper/primitives-go/v3/encoding], so what is written is what
the LoadFrom* side reads.

A file that is checked in must not hold credentials, so every [Secret] is left
out of it, key and all, and is expected to arrive from the environment.
WithSecretsRevealed writes them, for a file bound for a secret store instead. An
option given to the call applies to every file in it, and one in an
[Environment]'s Options to that file alone, so the call above writes localdev's
secrets and leaves production's out.

Each file is replaced rather than written into — a temporary file in the same
directory, synced, then renamed over the path — so a reader never sees half of
one, and the requested mode holds on every render, not only the first.

# Secrets

Every credential in this module's configs is a [Secret]: a string that loads
from the environment and from all three file formats like any other, prints as
"[REDACTED]", marshals as nothing, and gives up its value only to Reveal. A
config can be logged, dumped and rendered without a password in the output,
and every place the module uses one is a search for Reveal away.

# Durations

Every timeout, interval and TTL in this module's configs is a [Duration], which
reads and writes a Go duration string ("10m", "1h30m") in JSON, YAML, TOML and
the environment alike. A bare time.Duration is integer nanoseconds in JSON and a
string everywhere else, so the same file meant different things in different
formats; a Duration means one thing in all four, and a rendered file loads back
to the config it was rendered from. A number where a duration belongs is an
error that says to write the string, rather than three hundred nanoseconds.

# The variables themselves

[github.com/primandproper/primitives-go/v3/config/envvars] answers what the
overlay can actually read. The `env:` tags reachable from a configuration struct
are a closed, derivable set, and without WithStrict nothing at runtime checks it —
a variable one underscore off its tag is not read, the file value stands, and the
process comes up healthy and wrong. That package derives the set and emits it as
Go constants, so a deployment manifest is built from identifiers a compiler
checks.

# Upgrading from v2

LoadFromDotEnvFile no longer writes the file's contents into the process
environment. Code that read one of those variables with os.Getenv after the call
must read it from the loaded config instead. The same goes for anything else that
relied on the side effect: a later LoadFrom* call, a child process, or a library
that reads its own variables, as the AWS and OpenTelemetry SDKs do. A variable one
of those needs has to be set in the real environment.
*/
package config
