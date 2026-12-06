package main

import (
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

func mustManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
records:
  - {table: drafts, label: Drafts, owner: author_email, read: private, change: private}
  - {table: notes, label: Notes, read: public, change: public, reason: Shared by everyone}
`))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
