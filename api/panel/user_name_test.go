package panel

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-resty/resty/v2"
)

func TestGetUserListKeepsOptionalAccountNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"users":[
			{"id":1,"uuid":"u1","speed_limit":0,"device_limit":2,"email":" alice@example.com "},
			{"id":2,"uuid":"u2","username":"bob"},
			{"id":3,"uuid":"u3","email":123,"username":null},
			{"id":4,"uuid":"u4"}
		]}`))
	}))
	defer srv.Close()

	c := &Client{client: resty.New().SetBaseURL(srv.URL), APIHost: srv.URL}
	users, err := c.GetUserList()
	if err != nil {
		t.Fatalf("GetUserList() error = %v", err)
	}
	want := map[int]string{1: "alice@example.com", 2: "bob", 3: "", 4: ""}
	if len(users) != len(want) {
		t.Fatalf("got %d users, want %d", len(users), len(want))
	}
	for _, u := range users {
		if got := u.DisplayName(); got != want[u.Id] {
			t.Errorf("uid %d DisplayName() = %q, want %q", u.Id, got, want[u.Id])
		}
	}
	if users[0].DeviceLimit != 2 {
		t.Fatalf("device_limit lost: %+v", users[0])
	}
}
