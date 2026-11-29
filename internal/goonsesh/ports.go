package goonsesh

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// FreePort answers the first port from `port` on that nothing listens on at host, trying a few;
// 0 when none of them is free. Another program on 9977 must not keep the server from starting.
func FreePort(host string, port, tries int) int {
	for candidate := port; candidate < port+tries && candidate < 65536; candidate++ {
		listener, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(candidate)))
		if err != nil {
			continue
		}
		_ = listener.Close()
		return candidate
	}
	return 0
}

// RunningServer says whether a Goonsesh Server already answers on this computer at port: a second
// start (a double-click on the app that is in the tray already) is that, not a port conflict.
func RunningServer(port int) bool {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/goonsesh/identity", port))
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var identity map[string]any
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&identity) != nil {
		return false
	}
	_, ok := identity["serverId"]
	return ok
}

// ShowRunningServer asks the Goonsesh Server on this computer to bring its window up.
func ShowRunningServer(port int) {
	client := &http.Client{Timeout: 3 * time.Second}
	request, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/goonsesh/setup/show", port), strings.NewReader("{}"))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Goonsesh-Setup", "1")
	if response, err := client.Do(request); err == nil {
		_ = response.Body.Close()
	}
}
