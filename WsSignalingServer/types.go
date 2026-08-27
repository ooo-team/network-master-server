package main

import (
	"encoding/json"
	"sync"

	"github.com/gorilla/websocket"
)

// Peer представляет подключенного клиента
type Peer struct {
	ID       string
	Conn     *websocket.Conn
	RoomCode string
}

// SignalMessage представляет сообщение для сигналинга
type SignalMessage struct {
	Type    string          `json:"type"`
	From    string          `json:"from"`
	To      string          `json:"to"`
	Payload json.RawMessage `json:"payload"`
}

// Room представляет комнату с подключенными пирами
type Room struct {
	Code  string
	Peers map[string]*Peer
	// PeerOrder хранит ID пиров в порядке присоединения — map не гарантирует
	// порядок итерации, поэтому all_peers формируется из этого среза, а не из Peers.
	PeerOrder []string
	Mutex     sync.RWMutex
}

// Server представляет основной сервер
type Server struct {
	Rooms map[string]*Room
	Mutex sync.Mutex
}
