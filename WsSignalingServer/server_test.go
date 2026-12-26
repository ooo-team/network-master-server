package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testTimeout = 3 * time.Second

func startServer(t *testing.T) (*SignalingServer, string) {
	t.Helper()
	s := NewSignalingServer("", "")
	ts := httptest.NewServer(http.HandlerFunc(s.handleWebSocket))
	t.Cleanup(ts.Close)
	return s, "ws" + strings.TrimPrefix(ts.URL, "http")
}

func dialRaw(t *testing.T, base, id, room string, relay bool) *websocket.Conn {
	t.Helper()
	q := url.Values{"peer_id": {id}, "room": {room}}
	if relay {
		q.Set("relay", "1")
	}
	c, _, err := websocket.DefaultDialer.Dial(base+"?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("dial %s: %v", id, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// dial подключается и съедает собственный peer_joined.
func dial(t *testing.T, base, id, room string, relay bool) *websocket.Conn {
	t.Helper()
	c := dialRaw(t, base, id, room, relay)
	expectJoined(t, c, id)
	return c
}

func recv(t *testing.T, c *websocket.Conn) SignalMessage {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(testTimeout))
	var m SignalMessage
	if err := c.ReadJSON(&m); err != nil {
		t.Fatalf("read: %v", err)
	}
	return m
}

func expect(t *testing.T, c *websocket.Conn, typ, from, to string) SignalMessage {
	t.Helper()
	m := recv(t, c)
	if m.Type != typ || m.From != from || m.To != to {
		t.Fatalf("got type=%q from=%q to=%q, want type=%q from=%q to=%q", m.Type, m.From, m.To, typ, from, to)
	}
	return m
}

func expectJoined(t *testing.T, c *websocket.Conn, id string) SignalMessage {
	t.Helper()
	return expect(t, c, "peer_joined", id, "")
}

func expectRoute(t *testing.T, c *websocket.Conn, from, to, mode string) {
	t.Helper()
	m := expect(t, c, "route", from, to)
	if string(m.Payload) != `"`+mode+`"` {
		t.Fatalf("route payload %s, want %q", m.Payload, mode)
	}
}

// expectSilence проверяет отсутствие сообщений. Ломает соединение по таймауту,
// поэтому вызывается последним для данного сокета.
func expectSilence(t *testing.T, c *websocket.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var m SignalMessage
	if err := c.ReadJSON(&m); err == nil {
		t.Fatalf("unexpected message type=%q from=%q", m.Type, m.From)
	}
}

func send(t *testing.T, c *websocket.Conn, typ, from, to string, payload interface{}) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.WriteJSON(SignalMessage{Type: typ, From: from, To: to, Payload: raw}); err != nil {
		t.Fatalf("write %s: %v", typ, err)
	}
}

// barrier: offer от того же отправителя. Сообщения одного сокета обрабатываются
// по порядку, поэтому если адресат следующим получает этот offer, всё отправленное
// раньше уже было либо доставлено, либо отброшено.
func barrier(t *testing.T, sender *websocket.Conn, senderID string, target *websocket.Conn, targetID string) {
	t.Helper()
	send(t, sender, "offer", senderID, targetID, "barrier")
	m := expect(t, target, "offer", senderID, targetID)
	if string(m.Payload) != `"barrier"` {
		t.Fatalf("barrier payload %s", m.Payload)
	}
}

func b64(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }

func peerCount(s *SignalingServer) int {
	s.peerManager.mutex.RLock()
	defer s.peerManager.mutex.RUnlock()
	return len(s.peerManager.peers)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPeerJoinedRelayPeers(t *testing.T) {
	_, base := startServer(t)

	a := dialRaw(t, base, "a", "r", true)
	m := expectJoined(t, a, "a")
	if m.RelayPeers == nil || !reflect.DeepEqual(*m.RelayPeers, []string{"a"}) {
		t.Fatalf("relay_peers %v", m.RelayPeers)
	}

	b := dialRaw(t, base, "b", "r", false)
	for _, c := range []*websocket.Conn{a, b} {
		m = expectJoined(t, c, "b")
		if !reflect.DeepEqual(*m.RelayPeers, []string{"a"}) {
			t.Fatalf("relay_peers %v", *m.RelayPeers)
		}
	}

	c := dialRaw(t, base, "c", "r", true)
	for _, conn := range []*websocket.Conn{a, b, c} {
		m = expectJoined(t, conn, "c")
		if !reflect.DeepEqual(*m.RelayPeers, []string{"a", "c"}) {
			t.Fatalf("relay_peers %v", *m.RelayPeers)
		}
		var p map[string]json.RawMessage
		if err := json.Unmarshal(m.Payload, &p); err != nil || len(p) != 2 {
			t.Fatalf("payload keys changed: %s", m.Payload)
		}
		if string(p["peer_id"]) != `"c"` || string(p["all_peers"]) != `["a","b","c"]` {
			t.Fatalf("payload %s", m.Payload)
		}
	}

	// Без relay-участников поле всё равно присутствует пустым массивом.
	l := dialRaw(t, base, "l", "legacy", false)
	_ = l.SetReadDeadline(time.Now().Add(testTimeout))
	_, raw, err := l.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || string(top["relay_peers"]) != "[]" {
		t.Fatalf("legacy peer_joined %s", raw)
	}
}

func TestRouteRTCIsPersistent(t *testing.T) {
	_, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")

	send(t, a, "rtc_ready", "a", "b", nil)
	send(t, a, "rtc_ready", "a", "b", nil) // повтор
	barrier(t, a, "a", b, "b")             // одного rtc_ready недостаточно

	send(t, b, "rtc_ready", "b", "a", nil)
	expectRoute(t, a, "b", "a", "rtc")
	expectRoute(t, b, "a", "b", "rtc")

	// Ни relay_request, ни relay-данные уже ничего не меняют.
	send(t, a, "relay_request", "a", "b", nil)
	send(t, a, "relay", "a", "b", b64(4))
	send(t, b, "relay_request", "b", "a", nil)
	barrier(t, a, "a", b, "b")
	barrier(t, b, "b", a, "a")
}

func TestRouteRelayAndData(t *testing.T) {
	_, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")

	// До согласования relay-данные отбрасываются.
	send(t, a, "relay", "a", "b", b64(4))
	barrier(t, a, "a", b, "b")

	send(t, b, "rtc_ready", "b", "a", nil)
	send(t, a, "relay_request", "a", "b", nil)
	expectRoute(t, a, "b", "a", "relay")
	expectRoute(t, b, "a", "b", "relay")

	// Повторы и попытка переключения игнорируются.
	send(t, a, "rtc_ready", "a", "b", nil)
	send(t, b, "relay_request", "b", "a", nil)

	data := base64.StdEncoding.EncodeToString([]byte("hello"))
	send(t, a, "relay", "spoofed", "b", data)
	m := expect(t, b, "relay", "a", "b")
	if string(m.Payload) != `"`+data+`"` {
		t.Fatalf("relay payload %s", m.Payload)
	}
	send(t, b, "relay", "b", "a", data)
	expect(t, a, "relay", "b", "a")

	// Ровно 1 MiB проходит, 1 MiB + 1 и не-base64 отбрасываются.
	send(t, a, "relay", "a", "b", b64(maxRelayBytes))
	m = expect(t, b, "relay", "a", "b")
	if len(m.Payload) != len(b64(maxRelayBytes))+2 {
		t.Fatalf("1 MiB payload length %d", len(m.Payload))
	}
	send(t, a, "relay", "a", "b", b64(maxRelayBytes+1))
	send(t, a, "relay", "a", "b", "not base64!")
	send(t, a, "relay", "a", "b", 123)
	send(t, a, "relay", "a", "b", nil) // JSON null
	send(t, a, "relay", "a", "b", "")
	send(t, a, "relay", "a", "b", "aGVs\nbG8=") // base64-декодер пропустил бы \n
	// Следующим b получает именно валидный пакет: всё невалидное отброшено.
	send(t, a, "relay", "a", "b", data)
	m = expect(t, b, "relay", "a", "b")
	if string(m.Payload) != `"`+data+`"` {
		t.Fatalf("invalid relay reached peer: payload %s", m.Payload)
	}
}

// Регрессия: relay_request и сразу relay-данные, не дожидаясь route. Адресат
// получает строго route, затем relay; третий участник relay не видит и
// независимо выбирает rtc с отправителем.
func TestRelayRequestThenImmediateDataThreePeers(t *testing.T) {
	_, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")
	c := dial(t, base, "c", "r", true)
	expectJoined(t, a, "c")
	expectJoined(t, b, "c")

	data := base64.StdEncoding.EncodeToString([]byte("first"))
	send(t, a, "route", "a", "b", "rtc") // клиент не может подделать route
	send(t, a, "relay_request", "a", "b", nil)
	send(t, a, "relay", "a", "b", data)

	expectRoute(t, b, "a", "b", "relay")
	m := expect(t, b, "relay", "a", "b")
	if string(m.Payload) != `"`+data+`"` {
		t.Fatalf("relay payload %s", m.Payload)
	}
	expectRoute(t, a, "b", "a", "relay")

	// Пара a–c: одного rtc_ready от c недостаточно.
	send(t, c, "rtc_ready", "c", "a", nil)
	barrier(t, c, "c", a, "a")
	send(t, a, "rtc_ready", "a", "c", nil)
	expectRoute(t, a, "c", "a", "rtc")
	expectRoute(t, c, "a", "c", "rtc") // первое сообщение c: relay к нему не попал

	// relay a→c отбрасывается, relay a→b по-прежнему доставляется.
	send(t, a, "relay", "a", "c", data)
	send(t, a, "relay", "a", "b", data)
	expect(t, b, "relay", "a", "b")
	barrier(t, a, "a", c, "c")
}

func TestRelayRequiresBothOptIn(t *testing.T) {
	_, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", false)
	expectJoined(t, a, "b")

	send(t, a, "relay_request", "a", "b", nil)
	send(t, b, "relay_request", "b", "a", nil)
	send(t, a, "relay", "a", "b", b64(4))
	barrier(t, a, "a", b, "b")
	barrier(t, b, "b", a, "a")
}

func TestSpoofAndCrossRoomPrevention(t *testing.T) {
	_, base := startServer(t)
	a := dial(t, base, "a", "r1", true)
	b := dial(t, base, "b", "r1", true)
	expectJoined(t, a, "b")
	c := dial(t, base, "c", "r2", true)

	// from подменяется сервером.
	send(t, a, "answer", "c", "b", "sdp")
	expect(t, b, "answer", "a", "b")

	// Сообщения в чужую комнату не доходят и не создают маршрут.
	send(t, a, "offer", "a", "c", "sdp")
	send(t, a, "ice_candidate", "a", "c", "ice")
	send(t, a, "relay_request", "a", "c", nil)
	send(t, a, "relay", "a", "c", b64(4))
	barrier(t, a, "a", b, "b")
	expectSilence(t, c)
}

func TestDuplicatePeerIDRejected(t *testing.T) {
	s, base := startServer(t)
	a := dial(t, base, "a", "r", true)

	for _, room := range []string{"r", "other"} {
		dup := dialRaw(t, base, "a", room, true)
		_ = dup.SetReadDeadline(time.Now().Add(testTimeout))
		_, _, err := dup.ReadMessage()
		if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
			t.Fatalf("duplicate in %s: got %v, want policy violation close", room, err)
		}
	}
	if got := s.roomManager.GetPeersInRoom("r"); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("room peers %v", got)
	}
	if s.roomManager.GetRoom("other") != nil {
		t.Fatal("rejected peer created a room")
	}

	// Исходное соединение продолжает работать.
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")
	barrier(t, b, "b", a, "a")
}

func TestDisconnectCleansRouteAndAllowsRejoin(t *testing.T) {
	s, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")

	send(t, a, "relay_request", "a", "b", nil)
	expectRoute(t, a, "b", "a", "relay")
	expectRoute(t, b, "a", "b", "relay")

	b.Close()
	m := expect(t, a, "peer_left", "b", "")
	if string(m.Payload) != `{"peer_id":"b"}` {
		t.Fatalf("peer_left payload %s", m.Payload)
	}
	// ID освобождается под room.Mutex до рассылки peer_left — без ожидания.
	if s.peerManager.GetPeer("b") != nil {
		t.Fatal("peer b still registered when peer_left was received")
	}

	// Новый b с тем же ID начинает с чистого состояния маршрута.
	b2 := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")
	send(t, a, "relay", "a", "b", b64(4))
	barrier(t, a, "a", b2, "b")

	send(t, a, "rtc_ready", "a", "b", nil)
	send(t, b2, "rtc_ready", "b", "a", nil)
	expectRoute(t, a, "b", "a", "rtc")
	expectRoute(t, b2, "a", "b", "rtc")

	a.Close()
	b2.Close()
	waitFor(t, "room cleanup", func() bool {
		return len(s.roomManager.ListRooms()) == 0 && peerCount(s) == 0
	})
}

func TestOversizedMessageDisconnects(t *testing.T) {
	s, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	b := dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")

	_ = a.WriteJSON(SignalMessage{Type: "relay", To: "b", Payload: json.RawMessage(`"` + strings.Repeat("A", maxMessageSize) + `"`)})
	expect(t, b, "peer_left", "a", "")
	waitFor(t, "peer a unregistered", func() bool { return s.peerManager.GetPeer("a") == nil })
}

func TestAdminDeleteRoomCleansUp(t *testing.T) {
	s, base := startServer(t)
	a := dial(t, base, "a", "r", true)
	dial(t, base, "b", "r", true)
	expectJoined(t, a, "b")

	if !s.roomManager.DeleteRoom("r", s.peerManager) {
		t.Fatal("room not deleted")
	}
	waitFor(t, "peers unregistered", func() bool { return peerCount(s) == 0 })

	// Тот же ID и код комнаты сразу доступны.
	dial(t, base, "a", "r", true)
	if got := s.roomManager.GetPeersInRoom("r"); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("room peers %v", got)
	}
}

func TestConcurrentJoinLeave(t *testing.T) {
	s, base := startServer(t)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := url.Values{"peer_id": {fmt.Sprintf("p%d", i)}, "room": {fmt.Sprintf("r%d", i%3)}, "relay": {"1"}}
			c, _, err := websocket.DefaultDialer.Dial(base+"?"+q.Encode(), nil)
			if err != nil {
				errs <- err
				return
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(testTimeout))
			var m SignalMessage
			if err := c.ReadJSON(&m); err != nil || m.Type != "peer_joined" {
				errs <- fmt.Errorf("first message %q: %v", m.Type, err)
				return
			}
			_ = c.WriteJSON(SignalMessage{Type: "relay_request", To: fmt.Sprintf("p%d", (i+3)%40)})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	waitFor(t, "all rooms cleaned", func() bool {
		return len(s.roomManager.ListRooms()) == 0 && peerCount(s) == 0
	})
}
