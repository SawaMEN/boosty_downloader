package server

import (
	"testing"
	"time"
)

func TestManualSyncAndBulkDeleteOwnerScope(t *testing.T) {
	s, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, j := range []Job{
		{ID: "own", OwnerID: "owner", Author: "creator", PostID: "one", State: "done", AutoSync: true, IncludeComments: true},
		{ID: "foreign", OwnerID: "other", Author: "creator", PostID: "one", State: "done", AutoSync: true},
	} {
		if err := s.upsert(j); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []AuthorImport{
		{ID: "own-import", OwnerID: "owner", Author: "creator", State: "done", AutoSync: true, CreatedAt: now, UpdatedAt: now},
		{ID: "foreign-import", OwnerID: "other", Author: "creator", State: "done", AutoSync: true, CreatedAt: now, UpdatedAt: now},
	} {
		if _, err := s.createImports([]AuthorImport{v}); err != nil {
			t.Fatal(err)
		}
	}
	posts, authors, limited, err := s.prepareManualSync("owner", "creator", 10, 10)
	if err != nil || limited || len(posts) != 1 || posts[0] != "own" || len(authors) != 1 || authors[0] != "own-import" {
		t.Fatalf("unexpected sync: %v %v %v %v", posts, authors, limited, err)
	}
	if j, _ := s.get("own"); j.State != "queued" || !j.IncludeComments {
		t.Fatal("sync lost archive settings")
	}
	if j, _ := s.get("foreign"); j.State != "done" {
		t.Fatal("sync modified another owner's archive")
	}
	if _, err := s.removeOwned("owner", "", ""); err == nil {
		t.Fatal("bulk delete removed active tasks")
	}
	v, ok := s.claimImport("own-import")
	if !ok {
		t.Fatal("manual author scan missing")
	}
	v.State = "done"
	if err := s.updateImport(v); err != nil {
		t.Fatal(err)
	}
	j, _ := s.get("own")
	j.State = "done"
	if err := s.upsert(j); err != nil {
		t.Fatal(err)
	}
	if count, err := s.removeOwned("owner", "", ""); err != nil || count != 1 {
		t.Fatalf("bulk delete: %d %v", count, err)
	}
	if len(s.trashed("owner")) != 1 || len(s.trashed("other")) != 0 || s.importsFor("owner")[0].AutoSync || !s.importsFor("other")[0].AutoSync {
		t.Fatal("bulk delete failed to isolate owner or disable discovery")
	}
}
