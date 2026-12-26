package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type SignalingServer struct {
	peerManager *PeerManager
	roomManager *RoomManager
	adminUser   string
	adminPass   string
}

func NewSignalingServer(adminUser, adminPass string) *SignalingServer {
	pm := NewPeerManager()
	rm := NewRoomManager()
	rm.peers = pm
	return &SignalingServer{
		peerManager: pm,
		roomManager: rm,
		adminUser:   adminUser,
		adminPass:   adminPass,
	}
}

func (s *SignalingServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("websocket upgrade failed")
		return
	}

	q := r.URL.Query()
	peerID := q.Get("peer_id")
	roomCode := q.Get("room")
	if peerID == "" || roomCode == "" {
		log.Printf("rejecting connection: missing peer_id or room")
		conn.Close()
		return
	}

	peer := NewPeer(peerID, conn, q.Get("relay") == "1")
	defer peer.Close()

	if !s.peerManager.AddPeer(peer) {
		log.Printf("rejecting connection: duplicate peer_id")
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "duplicate peer_id"),
			time.Now().Add(writeWait))
		return
	}

	conn.SetReadLimit(maxMessageSize)
	go peer.writeLoop()
	room := s.roomManager.JoinRoom(roomCode, peer)

	for {
		var msg SignalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			var ce *websocket.CloseError
			if errors.As(err, &ce) {
				log.Printf("peer disconnected (close code %d)", ce.Code)
			} else {
				log.Printf("peer disconnected (no close frame)")
			}
			break
		}
		s.handleMessage(peer, room, msg)
	}

	// LeaveRoom освобождает ID в PeerManager под room.Mutex до peer_left и
	// удаления комнаты. RemovePeer ниже — идемпотентная страховка по identity
	// (например, после админского удаления комнаты).
	s.roomManager.LeaveRoom(peer)
	s.peerManager.RemovePeer(peer)
}

const (
	// maxRelayBytes — предельный размер декодированных игровых данных в relay.
	maxRelayBytes = 1 << 20
	// maxMessageSize — base64 от maxRelayBytes плюс запас на JSON-обёртку.
	maxMessageSize = (maxRelayBytes+2)/3*4 + 64*1024
)

// handleMessage обрабатывает входящее сообщение. Поле from клиента игнорируется:
// отправитель всегда определяется сокетом, адресат ищется только в его комнате.
func (s *SignalingServer) handleMessage(peer *Peer, room *Room, msg SignalMessage) {
	switch msg.Type {
	case "offer", "answer", "ice_candidate":
		if !room.ForwardSignal(peer, msg) {
			log.Printf("dropped %s: target not in room", msg.Type)
		}

	case "rtc_ready", "relay_request":
		if !room.HandleRouteSignal(peer, msg.Type, msg.To) {
			log.Printf("ignored %s", msg.Type)
		}

	case "relay":
		if !validRelayPayload(msg.Payload) {
			log.Printf("dropped relay: invalid payload (%d bytes)", len(msg.Payload))
			return
		}
		if !room.ForwardRelay(peer, msg.To, msg.Payload) {
			log.Printf("dropped relay (%d bytes): relay route not agreed", len(msg.Payload))
		}

	default:
		log.Printf("dropped message of unknown type (%d bytes)", len(msg.Type))
	}
}

// validRelayPayload: payload — непустая JSON-строка (не null) с base64 (std) без
// CR/LF, не больше maxRelayBytes после декодирования.
func validRelayPayload(payload json.RawMessage) bool {
	raw := bytes.TrimSpace(payload)
	if len(raw) == 0 || raw[0] != '"' {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false
	}
	// Декодер base64 молча пропускает \r и \n, поэтому их отсекаем явно.
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return false
	}
	if base64.StdEncoding.DecodedLen(len(s)) > maxRelayBytes+2 {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(data) <= maxRelayBytes
}

func (s *SignalingServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"status":"ok"}`)
}

// checkAdminAuth возвращает true если запрос прошёл Basic Auth. Если админские
// креды вообще не заданы в окружении, роут ведёт себя как несуществующий (404),
// а не как "работающий с дефолтным паролем".
func (s *SignalingServer) checkAdminAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.adminUser == "" || s.adminPass == "" {
		http.NotFound(w, r)
		return false
	}
	user, pass, ok := r.BasicAuth()
	if !ok ||
		subtle.ConstantTimeCompare([]byte(user), []byte(s.adminUser)) != 1 ||
		subtle.ConstantTimeCompare([]byte(pass), []byte(s.adminPass)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="nms-admin"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func writeAdminJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("error encoding admin response")
	}
}

// handleAdminRoomsCollection: GET выдаёт список комнат, DELETE сносит все разом.
func (s *SignalingServer) handleAdminRoomsCollection(w http.ResponseWriter, r *http.Request) {
	if !s.checkAdminAuth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeAdminJSON(w, map[string]interface{}{"rooms": s.roomManager.ListRooms()})
	case http.MethodDelete:
		n := s.roomManager.DeleteAllRooms(s.peerManager)
		log.Printf("🗑️  Admin: deleted all rooms (%d total)", n)
		writeAdminJSON(w, map[string]interface{}{"deleted_rooms": n})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAdminRoomByID: DELETE /admin/rooms/{roomCode} сносит одну конкретную комнату.
func (s *SignalingServer) handleAdminRoomByID(w http.ResponseWriter, r *http.Request) {
	if !s.checkAdminAuth(w, r) {
		return
	}
	roomCode := strings.TrimPrefix(r.URL.Path, "/admin/rooms/")
	if roomCode == "" {
		s.handleAdminRoomsCollection(w, r)
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.roomManager.DeleteRoom(roomCode, s.peerManager) {
		http.Error(w, "room not found", http.StatusNotFound)
		return
	}
	writeAdminJSON(w, map[string]interface{}{"deleted": true, "room": roomCode})
}

func (s *SignalingServer) Start(addr string) error {
	http.HandleFunc("/ws", s.handleWebSocket)
	http.HandleFunc("/health", s.handleHealth)

	if s.adminUser != "" && s.adminPass != "" {
		http.HandleFunc("/admin/rooms", s.handleAdminRoomsCollection)
		http.HandleFunc("/admin/rooms/", s.handleAdminRoomByID)
		log.Printf("admin room management enabled at /admin/rooms")
	} else {
		log.Printf("ADMIN_USER/ADMIN_PASSWORD not set — admin room management disabled")
	}

	log.Printf("signaling server listening on %s", addr)
	return http.ListenAndServe(addr, nil)
}
