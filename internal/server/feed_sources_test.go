package server

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestFeedSourcesKeepsPersonalAndPublicAuthorsSeparate(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	member := testMember(t, app, "reader")
	reader, _ := app.accounts.userByName("reader")
	for _, job := range []Job{
		{ID: "public", OwnerID: "admin", Author: "public-author", State: "done", SharedForAll: true},
		{ID: "dup", OwnerID: reader.ID, Author: "Public-Author", State: "done", SharedForAll: true},
		{ID: "direct", OwnerID: "admin", Author: "direct-author", State: "done", SharedWith: []string{reader.ID}},
		{ID: "private", OwnerID: "admin", Author: "private-author", State: "done"},
	} {
		if err := app.store.upsert(job); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.store.pinAuthor("admin", "admin-bookmark"); err != nil {
		t.Fatal(err)
	}
	if err := app.store.pinAuthor(reader.ID, "reader-bookmark"); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Public []string `json:"public"`
		Saved  []string `json:"saved"`
	}
	body := testArchiveResponse(t, app, member, "GET", "/api/feed/sources", "", 200)
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Public, []string{"public-author"}) || !reflect.DeepEqual(result.Saved, []string{"reader-bookmark"}) {
		t.Fatalf("unexpected feed sources: %+v", result)
	}
	testArchiveResponse(t, app, nil, "GET", "/api/feed/sources", "", 401)
}
