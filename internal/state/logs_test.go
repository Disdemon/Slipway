package state

import (
	"errors"
	"testing"
)

func TestLogSettingsAndDrains(t *testing.T) {
	s := openStore(t)
	if l, err := s.LogSettings(ctx); err != nil || l != DefaultLogSettings() {
		t.Fatalf("before any change: %+v %v", l, err)
	}
	for _, bad := range []LogSettings{
		{RetentionDays: 0, MaxMB: 1024},
		{RetentionDays: MaxLogRetentionDays + 1, MaxMB: 1024},
		{RetentionDays: 7, MaxMB: MinLogMB - 1},
		{RetentionDays: 7, MaxMB: MaxLogMB + 1},
	} {
		if err := s.SaveLogSettings(ctx, bad, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for _, want := range []LogSettings{{RetentionDays: 30, MaxMB: 2048}, {RetentionDays: 1, MaxMB: MinLogMB, HTTPLogs: true}} {
		if err := s.SaveLogSettings(ctx, want, t0); err != nil {
			t.Fatal(err)
		}
		if got, err := s.LogSettings(ctx); err != nil || got != want {
			t.Errorf("%+v %v, want %+v", got, err, want)
		}
	}

	var first LogDrain
	for i := range MaxLogDrains {
		d, err := s.CreateLogDrain(ctx, LogDrain{Name: "d", URL: "https://logs.example.com", Format: "json", HTTP: true, Projects: []string{"shop"}}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = d
		}
	}
	if _, err := s.CreateLogDrain(ctx, LogDrain{Name: "one more", URL: "https://logs.example.com", Format: "json"}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("past the limit: %v", err)
	}
	list, err := s.ListLogDrains(ctx)
	if err != nil || len(list) != MaxLogDrains {
		t.Fatalf("%d drains, %v", len(list), err)
	}
	if d := list[0]; d.URL != "https://logs.example.com" || d.Format != "json" || d.App || !d.HTTP || len(d.Projects) != 1 || len(d.Headers) != 0 {
		t.Errorf("drain = %+v", d)
	}
	if err := s.DeleteLogDrain(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLogDrain(ctx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}
