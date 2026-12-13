package devstack_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

type publicProject struct {
	source, hub string
	manifest    devstack.Manifest
}

func exampleProject(t *testing.T) publicProject {
	t.Helper()
	p := publicProject{source: t.TempDir(), hub: t.TempDir(), manifest: devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub",
		Files:        []string{"assets"},
		Compose:      map[string]devstack.Group{"app": {Files: []string{"compose.yml"}}},
		Components:   map[string]devstack.Component{"api": {Group: "app", Service: "api"}},
		Environments: map[string]devstack.Environment{"dev": {Private: "private/dev.json"}},
	}}
	p.write(t, "shop.yml", projectDocument(t, p.manifest))
	p.write(t, "compose.yml", "services:\n  api: {image: busybox:1.37}\n")
	p.write(t, "assets/banner.txt", "first")
	p.write(t, "private/dev.json", `{"TOKEN":"local"}`)
	p.write(t, "unlisted.txt", "local notes")
	return p
}

func projectDocument(t *testing.T, m devstack.Manifest) string {
	t.Helper()
	data, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": m})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (p publicProject) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(p.source, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func (p publicProject) register(t *testing.T) devstack.Registration {
	t.Helper()
	rev, err := devstack.RegisterProject(p.hub, filepath.Join(p.source, "shop.yml"), p.manifest)
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func checkPublicCopy(t *testing.T, dir, banner string) {
	t.Helper()
	for _, name := range []string{"devstack.yml", "compose.yml", "assets/banner.txt"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "assets/banner.txt" && string(data) != banner {
			t.Fatalf("unexpected banner in revision, want %q", banner)
		}
	}
	for _, name := range []string{"private/dev.json", "unlisted.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected %s to be excluded, got %v", name, err)
		}
	}
}

func TestProjectRevisionContract(t *testing.T) {
	p := exampleProject(t)
	first := p.register(t)
	if first.Unchanged || first.Digest == "" {
		t.Fatal("first registration must publish a revision")
	}
	p.write(t, "private/dev.json", `{"TOKEN":"rotated"}`)
	p.write(t, "unlisted.txt", "other notes")
	if repeat := p.register(t); !repeat.Unchanged || repeat.Digest != first.Digest {
		t.Fatal("local edits changed public revision")
	}
	p.write(t, "assets/banner.txt", "second")
	if devstack.SourceState(p.hub) != "stale" {
		t.Fatal("public edit should mark registered source stale")
	}
	second := p.register(t)
	if second.Unchanged || second.Digest == first.Digest {
		t.Fatal("public edit did not produce a new revision")
	}
	for digest, want := range map[string]string{first.Digest: "first", "": "second"} {
		_, dir, err := devstack.RegisteredProject(p.hub, digest)
		if err != nil {
			t.Fatal(err)
		}
		checkPublicCopy(t, dir, want)
	}
}

func TestRejectedPublicationContract(t *testing.T) {
	for _, name := range []string{"private/dev.json", "private", "missing.yml"} {
		t.Run(name, func(t *testing.T) {
			p := exampleProject(t)
			first := p.register(t)
			p.manifest.Files = append(p.manifest.Files, name)
			p.write(t, "shop.yml", projectDocument(t, p.manifest))
			if _, err := devstack.RegisterProject(p.hub, filepath.Join(p.source, "shop.yml"), p.manifest); err == nil {
				t.Fatal("invalid publication accepted")
			}
			current, dir, err := devstack.RegisteredProject(p.hub, "")
			if err != nil || current.Digest != first.Digest {
				t.Fatalf("last good revision lost: %v", err)
			}
			checkPublicCopy(t, dir, "first")
		})
	}
}

func TestProjectCacheContract(t *testing.T) {
	p := exampleProject(t)
	edge := t.TempDir()
	first := p.register(t)
	dir, err := devstack.CacheProject(edge, first.Digest, first.Archive)
	if err != nil {
		t.Fatal(err)
	}
	checkPublicCopy(t, dir, "first")
	p.write(t, "assets/banner.txt", "second")
	second := p.register(t)
	if _, err := devstack.CacheProject(edge, second.Digest, first.Archive); err == nil {
		t.Fatal("archive accepted under wrong revision")
	}
	if _, err := devstack.CachedProject(edge, second.Digest); err == nil {
		t.Fatal("rejected revision visible in cache")
	}
	dir, err = devstack.CachedProject(edge, first.Digest)
	if err != nil {
		t.Fatal(err)
	}
	checkPublicCopy(t, dir, "first")
	dir, err = devstack.CacheProject(edge, second.Digest, second.Archive)
	if err != nil {
		t.Fatal(err)
	}
	checkPublicCopy(t, dir, "second")
}

func uploadProject(t *testing.T, store *mailbox.Store, name string, data []byte) string {
	t.Helper()
	item, err := store.AddEnc(mailbox.Inbox, mailbox.Dir, mailbox.EncGzip, name, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return item.ID
}

func TestProjectTransferContract(t *testing.T) {
	p := exampleProject(t)
	var data bytes.Buffer
	if err := devstack.Bundle(filepath.Join(p.source, "shop.yml"), p.manifest, &data); err != nil {
		t.Fatal(err)
	}
	store := &mailbox.Store{Root: t.TempDir()}
	transient := uploadProject(t, store, "devstack-plan-shop", data.Bytes())
	permanent := uploadProject(t, store, "devstack-project", data.Bytes())
	if _, err := devstack.InstallBundle(p.hub, store, transient); err == nil {
		t.Fatal("preview installed as a project")
	}
	if _, release, err := devstack.PlanBundle(store, permanent); err == nil {
		release()
		t.Fatal("project consumed as a preview")
	}
	var preview, installed string
	func() {
		dir, release, err := devstack.PlanBundle(store, transient)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		preview = dir
		checkPublicCopy(t, preview, "first")
		if _, err := store.Find(mailbox.Inbox, transient); !errors.Is(err, mailbox.ErrNotFound) {
			t.Fatalf("expected preview upload to be consumed, got %v", err)
		}
		installed, err = devstack.InstallBundle(p.hub, store, permanent)
		if err != nil {
			t.Fatal(err)
		}
		checkPublicCopy(t, installed, "first")
	}()
	if _, err := os.Stat(preview); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("preview cleanup failed: %v", err)
	}
	checkPublicCopy(t, installed, "first")
	t.Run("installation can be retried", func(t *testing.T) {
		dir, err := devstack.InstallBundle(p.hub, store, permanent)
		if err != nil {
			t.Fatal(err)
		}
		checkPublicCopy(t, dir, "first")
	})
}

func TestCorruptTransferContract(t *testing.T) {
	store := &mailbox.Store{Root: t.TempDir()}
	bad := []byte("not a project archive")
	id := uploadProject(t, store, "devstack-plan-shop", bad)
	if _, release, err := devstack.PlanBundle(store, id); err == nil {
		release()
		t.Fatal("invalid preview accepted")
	}
	items, err := store.List(mailbox.Inbox)
	if err != nil || len(items) != 0 {
		t.Fatalf("failed preview was not discarded: %v", err)
	}
	id = uploadProject(t, store, "devstack-project", bad)
	if _, err := devstack.InstallBundle(t.TempDir(), store, id); err == nil {
		t.Fatal("invalid project accepted")
	}
}

func TestPublicationLockContract(t *testing.T) {
	p := exampleProject(t)
	original := p.register(t)
	p.write(t, "assets/banner.txt", "next")
	func() {
		release, err := devstack.LockProject(p.hub)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := devstack.RegisterProject(p.hub, filepath.Join(p.source, "shop.yml"), p.manifest); err == nil {
			t.Fatal("publication succeeded while another writer held the project")
		}
		current, dir, err := devstack.RegisteredProject(p.hub, "")
		if err != nil || current.Digest != original.Digest {
			t.Fatalf("readers lost the published revision: %v", err)
		}
		checkPublicCopy(t, dir, "first")
	}()
	if retry := p.register(t); retry.Digest == original.Digest {
		t.Fatal("retry did not publish the change")
	}
}

func TestProjectFragmentContract(t *testing.T) {
	p := exampleProject(t)
	initial := p.register(t)
	const name = "devstack.d/products/orders.yml"
	const fragment = "x-devstack: {selections: {orders: [api]}}\n"
	p.write(t, name, fragment)
	if devstack.SourceState(p.hub) != "stale" {
		t.Fatal("new fragment should mark the source stale")
	}
	revision := p.register(t)
	if revision.Digest == initial.Digest {
		t.Fatal("new fragment did not change the revision")
	}
	edge, err := devstack.CacheProject(t.TempDir(), revision.Digest, revision.Archive)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(edge, name))
	if err != nil || string(data) != fragment {
		t.Fatalf("fragment did not reach the edge intact: %v", err)
	}
	if err := os.Remove(filepath.Join(p.source, name)); err != nil {
		t.Fatal(err)
	}
	if devstack.SourceState(p.hub) != "stale" {
		t.Fatal("deleted fragment should mark the source stale")
	}
	if reverted := p.register(t); reverted.Digest != initial.Digest {
		t.Fatal("restoring public content should restore the original revision")
	}
}
