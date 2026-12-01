/*
Package keyring reads and writes secrets in the operating system's credential
store: the macOS Keychain, the Linux Secret Service, the Windows Credential
Manager. It is built over github.com/zalando/go-keyring, which reaches all three
without cgo.

It is the provider for a CLI or desktop app that keeps a user's token on the
user's machine, not for a service, which is why it is the one provider here that
also implements secrets.SecretWriter: such an app has to store the token after a
login and remove it on logout, where a service should rarely hold permission to
write its own secrets. It is also why secrets/config does not offer it. Selecting
it there would link go-keyring and its platform dependencies into every service
binary; a CLI constructs it directly with NewSecretSource.

# Addressing

The service name is fixed at construction, and a secret is then addressed by
name alone, which is go-keyring's user argument. An empty service name, or an
empty secret name on any method, is a wrapped errors.ErrEmptyInputParameter, and
the store is not asked.

# Errors

A secret that is not there, on GetSecret or DeleteSecret, returns an error
matching secrets.ErrSecretNotFound. Every other error from the store, go-keyring's
ErrSetDataTooBig and the absence of any credential store on the machine
included, is returned wrapped and still matches the original under errors.Is.

SetSecret overwrites a secret that is already there and rejects an empty value,
as the secrets.SecretWriter contract says.

# Cancellation

go-keyring takes no context, and a call can block on the operating system's
unlock prompt for as long as the user leaves it open. Each method returns the
context's error, without asking the store, if the context is already done; a
call already in flight is not interrupted, and returns when the store does.

# Observability

GetSecret records the same lookup counter, error counter and latency histogram
as every other secret source. SetSecret and DeleteSecret each get a span and an
info log line. All three observe the secret's name and never its value.

Close returns nil. The store is reached per call and nothing is held open.
*/
package keyring
