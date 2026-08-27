package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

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
	return &SignalingServer{
		peerManager: NewPeerManager(),
		roomManager: NewRoomManager(),
		adminUser:   adminUser,
		adminPass:   adminPass,
	}
}

func (s *SignalingServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket upgrade failed: %v", err)
		return
	}
	defer conn.Close()

	peerID := r.URL.Query().Get("peer_id")
	roomCode := r.URL.Query().Get("room")
	if peerID == "" || roomCode == "" {
		log.Printf("missing peer_id or room query params from %s", r.RemoteAddr)
		return
	}

	peer := &Peer{ID: peerID, Conn: conn}
	s.peerManager.AddPeer(peer)
	s.roomManager.AddPeerToRoom(roomCode, peer)

	allPeers := s.roomManager.GetPeersInRoom(roomCode)
	joinPayload, err := json.Marshal(map[string]interface{}{
		"peer_id":   peerID,
		"all_peers": allPeers,
	})
	if err != nil {
		log.Printf("error marshaling peer_joined payload: %v", err)
		return
	}

	s.roomManager.BroadcastToRoom(roomCode, SignalMessage{
		Type:    "peer_joined",
		From:    peerID,
		Payload: json.RawMessage(joinPayload),
	}, "")

	log.Printf("peer %s joined room %s (%d peers)", peerID, roomCode, len(allPeers))

	for {
		var msg SignalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			log.Printf("peer %s disconnected: %v", peerID, err)
			break
		}
		s.handleMessage(peer, msg)
	}

	s.peerManager.RemovePeer(peerID)
	if peer.RoomCode != "" {
		s.roomManager.RemovePeerFromRoom(peer.RoomCode, peerID)

		leftPayload, _ := json.Marshal(map[string]string{"peer_id": peerID})
		s.roomManager.BroadcastToRoom(peer.RoomCode, SignalMessage{
			Type:    "peer_left",
			From:    peerID,
			Payload: json.RawMessage(leftPayload),
		}, "")

		log.Printf("peer %s left room %s", peerID, peer.RoomCode)
	}
}

func (s *SignalingServer) handleMessage(peer *Peer, msg SignalMessage) {
	switch msg.Type {
	case "offer", "answer", "ice_candidate":
		if msg.To == "" {
			log.Printf("empty 'to' field on %s message from %s", msg.Type, peer.ID)
			return
		}
		target := s.peerManager.GetPeer(msg.To)
		if target == nil {
			log.Printf("peer %s not found for %s from %s", msg.To, msg.Type, peer.ID)
			return
		}
		if err := target.Conn.WriteJSON(msg); err != nil {
			log.Printf("error forwarding %s to %s: %v", msg.Type, msg.To, err)
		}

	default:
		log.Printf("unknown message type %q from peer %s", msg.Type, peer.ID)
	}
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
		log.Printf("error encoding admin response: %v", err)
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
