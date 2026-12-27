/*
Package argon2 is the argon2id authentication.Authenticator: the password
hasher this module recommends, and the only implementation of that interface it
ships.

# Cost is configurable, and it has a floor

A zero-value Config mints hashes at 64 MiB of memory, three iterations and four
lanes, which is RFC 9106's recommended profile for memory-constrained
environments. The salt is 16 bytes and the key 32, and neither is configurable.

Any of the three can be raised freely. Going down stops at a floor taken from
OWASP's argon2id minimums: at least 46 MiB, or at least 19 MiB with two or more
iterations. NewAuthenticator and Config.ValidateWithContext refuse anything
weaker. The floor exists because a tuning knob for password hashing is a knob
that gets turned down — under load, during an incident, by whoever is looking at
a latency graph — and the deployment that quietly runs at a tenth of the intended
cost is indistinguishable from the one that does not until its hashes are being
cracked.

Parallelism is a fixed number and never derived from the host's core count, so
every host in a fleet mints identical parameters and NeedsRehash gives the same
answer on all of them.

The memory is per concurrent hash, not per process. A burst of sign-ins is a
burst of 64 MiB allocations, and sizing a service's memory limit without
accounting for its peak concurrent logins is how this shows up as an OOM kill
rather than as latency. The default also costs roughly three times the CPU per
sign-in that v2's did, so size for peak concurrent sign-ins on both counts.

# Changing the cost later is safe

The encoded hash carries the parameters it was created with, and verification
reads them back out of the stored string rather than from the Config. So a new
cost keeps existing passwords verifiable: old hashes verify at their old cost,
new ones are minted at the new one.

Changing the Config does nothing to a hash already stored. NeedsRehash reports
the ones minted under other parameters, and a successful sign-in is the moment to
replace them, because it is the only time the password is in hand:

	ok, err := auth.PasswordMatches(ctx, stored, password)
	if err == nil && ok {
		if stale, _ := auth.NeedsRehash(stored); stale {
			// HashPassword(ctx, password) and store the result
		}
	}

# What a stored hash may ask for

Because a stored hash names its own cost, a corrupted or planted one could ask
for anything. PasswordMatches and NeedsRehash return an error for one recording
zero iterations, zero parallelism or an empty key, which argon2 cannot run with,
and for one recording more memory than a ceiling: 1 GiB, or four times
Config.MemoryKiB where that is larger. A deployment configured above 1 GiB that
later lowers its memory by more than a factor of four should check that its
existing hashes are still under the ceiling.

# Errors

PasswordMatches distinguishes a wrong password from a broken one: a non-match
is (false, nil), and err is populated only when the stored hash is malformed or
out of bounds, or the comparison could not be performed. A caller that treats any
error as a failed sign-in is correct; one that treats a failed sign-in as an
error is not.

# Upgrading from v2

Argon2Authenticator is now Authenticator, and NewArgon2Authenticator() is now
NewAuthenticator(&Config{}), which also returns an error.

Existing hashes keep verifying. v2 minted at one iteration, with parallelism
taken from the host, so they report NeedsRehash until they are re-minted. Until
then they also verify faster than a new hash does. A sign-in that compares
against a decoy hash for an unknown handle, as the authentication package
advises, spends the new cost on the decoy, and the difference in response time
can tell an unknown handle from an account whose hash is still old.
*/
package argon2
