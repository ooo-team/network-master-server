package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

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
}

func NewSignalingServer() *SignalingServer {
	return &SignalingServer{
		peerManager: NewPeerManager(),
		roomManager: NewRoomManager(),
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

func (s *SignalingServer) Start(addr string) error {
	http.HandleFunc("/ws", s.handleWebSocket)
	http.HandleFunc("/health", s.handleHealth)

	log.Printf("signaling server listening on %s", addr)
	return http.ListenAndServe(addr, nil)
}
