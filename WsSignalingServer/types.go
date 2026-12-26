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
	// Relay — клиент подключился с ?relay=1 и умеет согласовывать маршрут rtc/relay.
	Relay bool

	room      *Room
	send      chan SignalMessage // очередь исходящих; пишет только writeLoop
	done      chan struct{}
	closeOnce sync.Once
}

// SignalMessage представляет сообщение для сигналинга
type SignalMessage struct {
	Type    string          `json:"type"`
	From    string          `json:"from"`
	To      string          `json:"to"`
	Payload json.RawMessage `json:"payload"`
	// RelayPeers заполняется только в peer_joined: ID участников с relay=1.
	RelayPeers *[]string `json:"relay_peers,omitempty"`
}

// pairKey — неупорядоченная пара ID (a < b).
type pairKey struct{ a, b string }

// pairRoute — состояние выбора транспорта для пары relay-участников.
type pairRoute struct {
	ready map[string]bool
	mode  string // "", "rtc" или "relay"; после выбора не меняется
}

// Room представляет комнату с подключенными пирами
type Room struct {
	Code  string
	Peers map[string]*Peer
	// PeerOrder хранит ID пиров в порядке присоединения — map не гарантирует
	// порядок итерации, поэтому all_peers формируется из этого среза, а не из Peers.
	PeerOrder []string
	Mutex     sync.RWMutex

	routes map[pairKey]*pairRoute
	// closed — комната удалена из RoomManager; новые входы создают новую комнату.
	closed bool
}

// Server представляет основной сервер
type Server struct {
	Rooms map[string]*Room
	Mutex sync.Mutex
}
