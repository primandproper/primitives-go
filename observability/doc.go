/*
Package observability provides unified configuration and initialization for the four observability pillars: logging, metrics, tracing, and profiling.

Building pillars has no effect on the process's OpenTelemetry globals. A service
calls InstallGlobals once with the pillars it built, or registers them with
RegisterPillars, which does. Until one of those runs, no trace context crosses
the service's boundary in either direction.
*/
package observability
