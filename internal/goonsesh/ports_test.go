package goonsesh

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

func TestAPortSomethingElseHasIsPassedOver(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port
	free := FreePort("127.0.0.1", port, 20)
	if free == 0 || free == port {
		t.Fatalf("FreePort(%d) = %d", port, free)
	}
	if FreePort("127.0.0.1", port, 1) != 0 {
		t.Error("the taken port counted as free")
	}
}

func TestASecondStartKnowsTheFirst(t *testing.T) {
	shown := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/goonsesh/identity":
			_, _ = w.Write([]byte(`{"serverId":""}`))
		case "/goonsesh/setup/show":
			if r.Method == http.MethodPost && r.Header.Get("X-Goonsesh-Setup") == "1" {
				shown++
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	address, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(address.Port())
	if !RunningServer(port) {
		t.Fatal("a running Goonsesh Server was not recognised")
	}
	ShowRunningServer(port)
	if shown != 1 {
		t.Errorf("asked to show %d times", shown)
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer other.Close()
	address, _ = url.Parse(other.URL)
	port, _ = strconv.Atoi(address.Port())
	if RunningServer(port) {
		t.Error("another program counted as Goonsesh Server")
	}
}
