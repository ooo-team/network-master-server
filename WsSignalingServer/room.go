package main

import (
	"log"
	"sync"
)

// RoomManager управляет комнатами
type RoomManager struct {
	rooms map[string]*Room
	mutex sync.RWMutex
}

// NewRoomManager создает новый менеджер комнат
func NewRoomManager() *RoomManager {
	rm := &RoomManager{
		rooms: make(map[string]*Room),
	}
	log.Printf("🏠 RoomManager created")
	return rm
}

// CreateRoom создает новую комнату
func (rm *RoomManager) CreateRoom(roomCode string) *Room {
	log.Printf("🏗️  Creating new room: %s", roomCode)
	rm.mutex.Lock()
	defer rm.mutex.Unlock()

	room := &Room{
		Code:      roomCode,
		Peers:     make(map[string]*Peer),
		PeerOrder: make([]string, 0),
	}
	rm.rooms[roomCode] = room
	log.Printf("✅ Room %s created successfully", roomCode)
	return room
}

// GetRoom возвращает комнату по коду
func (rm *RoomManager) GetRoom(roomCode string) *Room {
	rm.mutex.RLock()
	defer rm.mutex.RUnlock()
	return rm.rooms[roomCode]
}

// AddPeerToRoom добавляет пира в комнату
func (rm *RoomManager) AddPeerToRoom(roomCode string, peer *Peer) bool {
	log.Printf("🏠 RoomManager: Adding peer %s to room %s", peer.ID, roomCode)

	room := rm.GetRoom(roomCode)
	if room == nil {
		log.Printf("🏗️  Room %s doesn't exist, creating new room", roomCode)
		room = rm.CreateRoom(roomCode)
	} else {
		log.Printf("🏠 Room %s already exists, adding peer to existing room", roomCode)
	}

	room.Mutex.Lock()
	defer room.Mutex.Unlock()

	_, alreadyInRoom := room.Peers[peer.ID]
	peer.RoomCode = roomCode
	room.Peers[peer.ID] = peer
	if !alreadyInRoom {
		room.PeerOrder = append(room.PeerOrder, peer.ID)
	}
	log.Printf("✅ Peer %s successfully joined room %s", peer.ID, roomCode)
	log.Printf("📊 Room %s now has %d peers: %v", roomCode, len(room.Peers), room.PeerOrder)
	return true
}

// RemovePeerFromRoom удаляет пира из комнаты
func (rm *RoomManager) RemovePeerFromRoom(roomCode string, peerID string) {
	log.Printf("➖ RoomManager: Removing peer %s from room %s", peerID, roomCode)

	room := rm.GetRoom(roomCode)
	if room == nil {
		log.Printf("❌ Room %s not found, cannot remove peer %s", roomCode, peerID)
		return
	}

	room.Mutex.Lock()
	defer room.Mutex.Unlock()

	delete(room.Peers, peerID)
	for i, id := range room.PeerOrder {
		if id == peerID {
			room.PeerOrder = append(room.PeerOrder[:i], room.PeerOrder[i+1:]...)
			break
		}
	}
	log.Printf("✅ Peer %s removed from room %s", peerID, roomCode)
	log.Printf("📊 Room %s now has %d peers: %v", roomCode, len(room.Peers), room.PeerOrder)

	// Если комната пустая, удаляем её
	if len(room.Peers) == 0 {
		rm.mutex.Lock()
		delete(rm.rooms, roomCode)
		rm.mutex.Unlock()
		log.Printf("🗑️  Room %s deleted (empty)", roomCode)
	}
}

// BroadcastToRoom отправляет сообщение всем пирам в комнате
func (rm *RoomManager) BroadcastToRoom(roomCode string, message SignalMessage, excludePeerID string) {
	log.Printf("📢 RoomManager: Broadcasting message to room %s (exclude: %s)", roomCode, excludePeerID)

	room := rm.GetRoom(roomCode)
	if room == nil {
		log.Printf("❌ Room %s not found, cannot broadcast", roomCode)
		return
	}

	room.Mutex.Lock()
	defer room.Mutex.Unlock()

	log.Printf("📊 Broadcasting to %d peers in room %s", len(room.Peers), roomCode)
	sentCount := 0
	for peerID, peer := range room.Peers {
		if peerID != excludePeerID {
			log.Printf("📤 Sending message to peer %s in room %s", peerID, roomCode)
			if err := peer.Conn.WriteJSON(message); err != nil {
				log.Printf("❌ Error sending message to peer %s: %v", peerID, err)
			} else {
				log.Printf("✅ Successfully sent message to peer %s", peerID)
				sentCount++
			}
		} else {
			log.Printf("⏭️  Skipping peer %s (excluded)", peerID)
		}
	}
	log.Printf("📈 Broadcast completed: sent to %d/%d peers in room %s", sentCount, len(room.Peers), roomCode)
}

// ListRooms возвращает код каждой комнаты и количество пиров в ней
func (rm *RoomManager) ListRooms() map[string]int {
	rm.mutex.RLock()
	defer rm.mutex.RUnlock()

	result := make(map[string]int, len(rm.rooms))
	for code, room := range rm.rooms {
		room.Mutex.RLock()
		result[code] = len(room.Peers)
		room.Mutex.RUnlock()
	}
	return result
}

// DeleteRoom принудительно удаляет комнату и разрывает соединения всех её пиров
// (в т.ч. "зависших" — с мёртвым соединением, которое сервер сам ещё не заметил).
// pm нужен, чтобы закрыть Conn и убрать пиров из общего PeerManager, а не только из комнаты.
func (rm *RoomManager) DeleteRoom(roomCode string, pm *PeerManager) bool {
	rm.mutex.Lock()
	room, exists := rm.rooms[roomCode]
	if exists {
		delete(rm.rooms, roomCode)
	}
	rm.mutex.Unlock()

	if !exists {
		return false
	}

	room.Mutex.RLock()
	peerIDs := make([]string, 0, len(room.Peers))
	for id := range room.Peers {
		peerIDs = append(peerIDs, id)
	}
	room.Mutex.RUnlock()

	for _, id := range peerIDs {
		pm.RemovePeer(id) // закрывает Conn и убирает пира из PeerManager
	}

	log.Printf("🗑️  Admin: room %s force-deleted (%d peers disconnected)", roomCode, len(peerIDs))
	return true
}

// DeleteAllRooms удаляет вообще все комнаты, возвращает сколько было удалено
func (rm *RoomManager) DeleteAllRooms(pm *PeerManager) int {
	rm.mutex.RLock()
	codes := make([]string, 0, len(rm.rooms))
	for code := range rm.rooms {
		codes = append(codes, code)
	}
	rm.mutex.RUnlock()

	for _, code := range codes {
		rm.DeleteRoom(code, pm)
	}
	return len(codes)
}

// GetPeersInRoom возвращает список ID всех пиров в комнате
func (rm *RoomManager) GetPeersInRoom(roomCode string) []string {
	log.Printf("📋 RoomManager: Getting peers list for room %s", roomCode)

	room := rm.GetRoom(roomCode)
	if room == nil {
		log.Printf("❌ Room %s not found", roomCode)
		return []string{}
	}

	room.Mutex.RLock()
	defer room.Mutex.RUnlock()

	peerIDs := make([]string, len(room.PeerOrder))
	copy(peerIDs, room.PeerOrder)

	log.Printf("📋 Room %s has %d peers: %v", roomCode, len(peerIDs), peerIDs)
	return peerIDs
}
