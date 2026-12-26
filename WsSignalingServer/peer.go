package main

import (
	"log"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	writeWait     = 10 * time.Second
	sendQueueSize = 128
)

// NewPeer создаёт пира с собственной очередью исходящих сообщений.
func NewPeer(id string, conn *websocket.Conn, relay bool) *Peer {
	return &Peer{
		ID:    id,
		Conn:  conn,
		Relay: relay,
		send:  make(chan SignalMessage, sendQueueSize),
		done:  make(chan struct{}),
	}
}

// enqueue ставит сообщение в очередь без блокировки. Порядок постановки
// сохраняется при записи. Переполненная очередь означает медленного клиента —
// его соединение закрывается.
func (p *Peer) enqueue(msg SignalMessage) bool {
	select {
	case <-p.done:
		return false
	default:
	}
	select {
	case p.send <- msg:
		return true
	default:
		log.Printf("peer send queue full, disconnecting")
		p.Close()
		return false
	}
}

// Close закрывает соединение и останавливает writeLoop; идемпотентен.
func (p *Peer) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
		p.Conn.Close()
	})
}

// writeLoop — единственный писатель данных в Conn (Close/WriteControl gorilla
// разрешает вызывать параллельно).
func (p *Peer) writeLoop() {
	for {
		select {
		case <-p.done:
			return
		case msg := <-p.send:
			_ = p.Conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := p.Conn.WriteJSON(msg); err != nil {
				log.Printf("write to peer failed, disconnecting")
				p.Close()
				return
			}
		}
	}
}

// PeerManager управляет подключенными пирами
type PeerManager struct {
	peers map[string]*Peer
	mutex sync.RWMutex
}

// NewPeerManager создает новый менеджер пиров
func NewPeerManager() *PeerManager {
	pm := &PeerManager{
		peers: make(map[string]*Peer),
	}
	log.Printf("👥 PeerManager created")
	return pm
}

// AddPeer регистрирует пира; false, если такой peer_id уже подключён.
func (pm *PeerManager) AddPeer(peer *Peer) bool {
	pm.mutex.Lock()
	defer pm.mutex.Unlock()
	if _, exists := pm.peers[peer.ID]; exists {
		return false
	}
	pm.peers[peer.ID] = peer
	log.Printf("➕ Peer added (total %d)", len(pm.peers))
	return true
}

// RemovePeer закрывает соединение и удаляет пира, только если под его ID
// зарегистрирован именно этот объект (защита от устаревшего ID после переподключения).
func (pm *PeerManager) RemovePeer(peer *Peer) {
	peer.Close()
	pm.mutex.Lock()
	defer pm.mutex.Unlock()
	if pm.peers[peer.ID] == peer {
		delete(pm.peers, peer.ID)
		log.Printf("➖ Peer removed (total %d)", len(pm.peers))
	}
}

// GetPeer возвращает пира по ID
func (pm *PeerManager) GetPeer(peerID string) *Peer {
	pm.mutex.RLock()
	defer pm.mutex.RUnlock()
	return pm.peers[peerID]
}

// GetAllPeers возвращает всех пиров
func (pm *PeerManager) GetAllPeers() map[string]*Peer {
	pm.mutex.RLock()
	defer pm.mutex.RUnlock()
	return pm.peers
}
