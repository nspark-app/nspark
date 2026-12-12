package app

import (
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

func TestPluginTelemetryTrackerRejectsStaleSnapshots(t *testing.T) {
	var events []telemetry.Event
	tracker := &pluginTelemetryTracker{
		recordTelemetry: func(event telemetry.Event) { events = append(events, event) },
	}
	tracker.Seed(installflow.State{
		Revision: 10,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "1.0.0")},
	})

	tracker.Apply(installflow.State{
		Revision: 12,
		Phase:    installflow.Complete,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "2.0.0")},
	})
	tracker.Apply(installflow.State{
		Revision: 11,
		Phase:    installflow.Complete,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "1.5.0")},
	})
	tracker.Apply(installflow.State{
		Revision: 12,
		Phase:    installflow.Complete,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "2.0.0")},
	})

	want := []telemetry.Event{{
		Type:          telemetry.EventUpdate,
		PluginID:      "dev.example.tool",
		PluginVersion: "2.0.0",
	}}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %+v, want %+v", events, want)
	}
}

func TestPluginTelemetryTrackerReportsInstallOnceAfterIntermediateState(t *testing.T) {
	var events []telemetry.Event
	tracker := &pluginTelemetryTracker{
		recordTelemetry: func(event telemetry.Event) { events = append(events, event) },
	}
	tracker.Seed(installflow.State{Revision: 4})

	tracker.Apply(installflow.State{
		Revision: 5,
		Phase:    installflow.Preparing,
		Records:  nil,
	})
	tracker.Apply(installflow.State{
		Revision: 6,
		Phase:    installflow.Complete,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "1.0.0")},
	})
	tracker.Apply(installflow.State{
		Revision: 7,
		Phase:    installflow.Complete,
		Records:  []catalog.Record{telemetryRecord("dev.example.tool", "1.0.0")},
	})

	want := []telemetry.Event{{
		Type:          telemetry.EventInstall,
		PluginID:      "dev.example.tool",
		PluginVersion: "1.0.0",
	}}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %+v, want %+v", events, want)
	}
}

func telemetryRecord(id, version string) catalog.Record {
	return catalog.Record{Manifest: manifest.Manifest{ID: id, Version: version}}
}
