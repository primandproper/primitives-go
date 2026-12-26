// Package webauthncfg assembles a WebAuthn relying party, and a cache-backed
// ceremony store, from environment configuration.
//
// A relying party is the domain, the display name, the permitted origins and
// the ceremony deadline, over a store that holds a challenge for the seconds
// between the two halves of a ceremony. Nothing here owns a table.
//
// Use the redis cache. The memory provider is per-process, so a challenge issued
// by one replica cannot be answered on another, and a fleet running it fails a
// fraction of registrations and logins while looking configured. A deployment
// that would rather hold ceremony state in SQL — which is what most should do —
// calls platform-go's webauthnsessionscfg instead; that package selects between
// this store and the table, and delegates here for the half it does not own.
//
// # Why Provider has one value
//
// Config.Provider names the ceremony store, and ProviderCache is the only value
// this package builds. Unset takes it, and NewSessionStore refuses anything
// else with errors.ErrUnknownProvider.
//
// The choice between a cache and a SQL table is made in platform-go, by
// authentication/webauthnsessions/config (webauthnsessionscfg), which owns the
// Database block and the SweepInterval only the table reads. A provider string
// that selects between two stores belongs with the implementation that created
// the choice, and the table is that implementation: nothing in this module owns
// one, and this module never imports platform-go.
//
// The field is declared here all the same, so that the PROVIDER variable is read
// by somebody. Without it, a deployment that set PROVIDER=database and wired
// this package would get a cache and no word about it. The refusal is in
// NewSessionStore rather than in ValidateWithContext because webauthnsessionscfg
// embeds this Config and validates it first, so a validation rule here would
// fail every SQL deployment.
//
// The defaults differ, deliberately. webauthnsessionscfg defaults to the table,
// because between a loud failure and a quiet one it prefers the loud one. A
// deployment reaching this package directly has said it wants the cache.
//
// # Why NewRelyingParty takes a store
//
// It used to take a database.Client and build the store itself, which is what
// made it name the table package. Now it takes the webauthn.SessionStore, and
// that is the line the whole split runs along: a constructor that receives a
// store crosses nothing, and a constructor that builds one by dispatching on a
// provider string names every package it might build from.
//
// Both shapes are still available. webauthnsessionscfg.NewRelyingParty takes the
// client and does the selecting, so a caller wiring the common case writes what
// it wrote before.
//
// # Why it was not the other two exits
//
// Keeping the config whole on the domain side would leave webauthn shipping no
// config subpackage at all, against the convention every other package here
// follows, so a consumer wanting the protocol engine would import the module
// that owns the ceremony table to configure it. That cost is paid forever, at
// every wiring site.
//
// Conceding that an interface with a table-owning implementation is a domain
// noun would keep webauthn here whole. It is coherent, and it is a bigger claim
// than this one field: it moves four packages back across a line drawn
// deliberately.
package webauthncfg
