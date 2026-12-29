/*
Package teardown is how a component in this module releases what it holds when a
do container shuts down.

samber/do calls a method named Shutdown and never one named Close, so a component
that offers only Close is skipped, and whatever it had buffered is lost without a
report. Every type this module registers with do.Provide that has a Close
therefore also has a Shutdown(context.Context) error, and this package's test
holds them to it.

Once is what most of those methods are built on. Two things about them are easy
to get wrong separately in each one: a release that cannot take a context has to
be waited for under one, and a container and its owner may both ask for the same
release.
*/
package teardown
