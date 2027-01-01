// Package telemetry is the one setup call for a Go service's logs, traces and metrics: JSON slog on
// stdout, and OpenTelemetry exported over OTLP/HTTP.
//
// Call Setup once, in the composition root. Libraries do not import this package: they take a
// *slog.Logger and use the OpenTelemetry API, whose globals Setup installs. They may import the obs
// package of this module, and no other.
package telemetry
