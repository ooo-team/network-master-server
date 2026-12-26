package main

import (
	"encoding/json"
	"log"
	"sync"
)

// Порядок блокировок: room.Mutex → rm.mutex и room.Mutex → pm.mutex. rm.mutex и
// pm.mutex никогда не удерживаются при захвате room.Mutex. Все отправки в комнате — неблокирующая постановка в
// очередь пира под room.Mutex, поэтому порядок событий комнаты и маршрутов
// совпадает с порядком доставки, а медленный клиент не блокирует комнату.

// RoomManager управляет комнатами
type RoomManager struct {
	rooms map[string]*Room
	mutex sync.RWMutex
	// peers освобождает peer_id в LeaveRoom под room.Mutex; nil — освобождает вызывающий.
	peers *PeerManager
}

// NewRoomManager создает новый менеджер комнат
func NewRoomManager() *RoomManager {
	rm := &RoomManager{
		rooms: make(map[string]*Room),
	}
	log.Printf("🏠 RoomManager created")
	return rm
}

func newRoom(code string) *Room {
	return &Room{
		Code:      code,
		Peers:     make(map[string]*Peer),
		PeerOrder: make([]string, 0),
		routes:    make(map[pairKey]*pairRoute),
	}
}

func makePairKey(x, y string) pairKey {
	if x > y {
		x, y = y, x
	}
	return pairKey{x, y}
}

// GetRoom возвращает комнату по коду
func (rm *RoomManager) GetRoom(roomCode string) *Room {
	rm.mutex.RLock()
	defer rm.mutex.RUnlock()
	return rm.rooms[roomCode]
}

func (rm *RoomManager) getOrCreateRoom(roomCode string) *Room {
	rm.mutex.Lock()
	defer rm.mutex.Unlock()
	if room := rm.rooms[roomCode]; room != nil {
		return room
	}
	room := newRoom(roomCode)
	rm.rooms[roomCode] = room
	log.Printf("🏗️  Room created")
	return room
}

// JoinRoom добавляет пира в комнату и атомарно рассылает peer_joined всем её участникам.
func (rm *RoomManager) JoinRoom(roomCode string, peer *Peer) *Room {
	for {
		room := rm.getOrCreateRoom(roomCode)
		room.Mutex.Lock()
		if room.closed {
			// Комната удалена между поиском и блокировкой; она уже убрана из карты.
			room.Mutex.Unlock()
			continue
		}
		peer.RoomCode = roomCode
		peer.room = room
		if _, exists := room.Peers[peer.ID]; !exists {
			room.PeerOrder = append(room.PeerOrder, peer.ID)
		}
		room.Peers[peer.ID] = peer

		allPeers := make([]string, len(room.PeerOrder))
		copy(allPeers, room.PeerOrder)
		relayPeers := make([]string, 0, len(allPeers))
		for _, id := range allPeers {
			if room.Peers[id].Relay {
				relayPeers = append(relayPeers, id)
			}
		}
		joinPayload, _ := json.Marshal(map[string]interface{}{
			"peer_id":   peer.ID,
			"all_peers": allPeers,
		})
		room.broadcastLocked(SignalMessage{
			Type:       "peer_joined",
			From:       peer.ID,
			Payload:    json.RawMessage(joinPayload),
			RelayPeers: &relayPeers,
		})
		log.Printf("peer joined room (%d peers)", len(allPeers))
		room.Mutex.Unlock()
		return room
	}
}

// LeaveRoom удаляет пира (только этот объект), сбрасывает маршруты его пар,
// освобождает его peer_id в PeerManager, затем удаляет пустую комнату или
// рассылает peer_left оставшимся. Всё под room.Mutex: к моменту peer_left и
// удаления комнаты ID уже свободен, а повторный вход с тем же ID встанет в
// комнату только после этого peer_left.
func (rm *RoomManager) LeaveRoom(peer *Peer) {
	room := peer.room
	if room == nil {
		return
	}
	room.Mutex.Lock()
	defer room.Mutex.Unlock()

	if room.Peers[peer.ID] != peer {
		return
	}
	delete(room.Peers, peer.ID)
	for i, id := range room.PeerOrder {
		if id == peer.ID {
			room.PeerOrder = append(room.PeerOrder[:i], room.PeerOrder[i+1:]...)
			break
		}
	}
	for key := range room.routes {
		if key.a == peer.ID || key.b == peer.ID {
			delete(room.routes, key)
		}
	}
	if rm.peers != nil {
		rm.peers.RemovePeer(peer) // только этот объект; новый пир с тем же ID не затрагивается
	}
	log.Printf("peer left room (%d peers)", len(room.Peers))

	if len(room.Peers) == 0 {
		if !room.closed {
			room.closed = true
			rm.mutex.Lock()
			if rm.rooms[room.Code] == room {
				delete(rm.rooms, room.Code)
			}
			rm.mutex.Unlock()
			log.Printf("🗑️  Room deleted (empty)")
		}
		return
	}

	leftPayload, _ := json.Marshal(map[string]string{"peer_id": peer.ID})
	room.broadcastLocked(SignalMessage{
		Type:    "peer_left",
		From:    peer.ID,
		Payload: json.RawMessage(leftPayload),
	})
}

// broadcastLocked ставит сообщение в очередь всем участникам. Требует room.Mutex.
func (room *Room) broadcastLocked(msg SignalMessage) {
	for _, id := range room.PeerOrder {
		room.Peers[id].enqueue(msg)
	}
}

// memberLocked проверяет, что отправитель — текущий участник живой комнаты,
// и возвращает другого участника-адресата. Требует room.Mutex.
func (room *Room) memberLocked(sender *Peer, to string) *Peer {
	if room.closed || room.Peers[sender.ID] != sender || to == "" || to == sender.ID {
		return nil
	}
	return room.Peers[to]
}

// relayPairLocked — как memberLocked, но оба участника должны быть с relay=1.
func (room *Room) relayPairLocked(sender *Peer, to string) *Peer {
	target := room.memberLocked(sender, to)
	if target == nil || !sender.Relay || !target.Relay {
		return nil
	}
	return target
}

// ForwardSignal пересылает offer/answer/ice_candidate участнику той же комнаты.
func (room *Room) ForwardSignal(sender *Peer, msg SignalMessage) bool {
	room.Mutex.Lock()
	defer room.Mutex.Unlock()
	target := room.memberLocked(sender, msg.To)
	if target == nil {
		return false
	}
	return target.enqueue(SignalMessage{Type: msg.Type, From: sender.ID, To: target.ID, Payload: msg.Payload})
}

// HandleRouteSignal обрабатывает rtc_ready / relay_request. Первый из событий
// «оба rtc_ready» или «любой relay_request» выбирает транспорт пары навсегда
// (до выхода одного из пиров); повторы игнорируются.
func (room *Room) HandleRouteSignal(sender *Peer, msgType, to string) bool {
	room.Mutex.Lock()
	defer room.Mutex.Unlock()
	target := room.relayPairLocked(sender, to)
	if target == nil {
		return false
	}
	key := makePairKey(sender.ID, target.ID)
	rt := room.routes[key]
	if rt == nil {
		rt = &pairRoute{ready: make(map[string]bool, 2)}
		room.routes[key] = rt
	}
	if rt.mode != "" {
		return false
	}
	switch msgType {
	case "rtc_ready":
		rt.ready[sender.ID] = true
		if !rt.ready[target.ID] {
			return true
		}
		rt.mode = "rtc"
	case "relay_request":
		rt.mode = "relay"
	default:
		return false
	}
	payload := json.RawMessage(`"` + rt.mode + `"`)
	sender.enqueue(SignalMessage{Type: "route", From: target.ID, To: sender.ID, Payload: payload})
	target.enqueue(SignalMessage{Type: "route", From: sender.ID, To: target.ID, Payload: payload})
	log.Printf("route %s selected", rt.mode)
	return true
}

// ForwardRelay пересылает relay-данные только если для пары согласован relay.
// Уведомления route ставятся в очередь под той же блокировкой до смены режима,
// поэтому всегда опережают данные.
func (room *Room) ForwardRelay(sender *Peer, to string, payload json.RawMessage) bool {
	room.Mutex.Lock()
	defer room.Mutex.Unlock()
	target := room.relayPairLocked(sender, to)
	if target == nil {
		return false
	}
	rt := room.routes[makePairKey(sender.ID, target.ID)]
	if rt == nil || rt.mode != "relay" {
		return false
	}
	return target.enqueue(SignalMessage{Type: "relay", From: sender.ID, To: target.ID, Payload: payload})
}

// ListRooms возвращает код каждой комнаты и количество пиров в ней
func (rm *RoomManager) ListRooms() map[string]int {
	rm.mutex.RLock()
	rooms := make([]*Room, 0, len(rm.rooms))
	for _, room := range rm.rooms {
		rooms = append(rooms, room)
	}
	rm.mutex.RUnlock()

	result := make(map[string]int, len(rooms))
	for _, room := range rooms {
		room.Mutex.RLock()
		if !room.closed {
			result[room.Code] = len(room.Peers)
		}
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

	room.Mutex.Lock()
	room.closed = true
	peers := make([]*Peer, 0, len(room.Peers))
	for _, p := range room.Peers {
		peers = append(peers, p)
	}
	room.Mutex.Unlock()

	for _, p := range peers {
		pm.RemovePeer(p) // закрывает Conn; обработчик соединения доделает очистку
	}

	log.Printf("🗑️  Admin: room force-deleted (%d peers disconnected)", len(peers))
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

	n := 0
	for _, code := range codes {
		if rm.DeleteRoom(code, pm) {
			n++
		}
	}
	return n
}

// GetPeersInRoom возвращает список ID всех пиров в комнате
func (rm *RoomManager) GetPeersInRoom(roomCode string) []string {
	room := rm.GetRoom(roomCode)
	if room == nil {
		return []string{}
	}

	room.Mutex.RLock()
	defer room.Mutex.RUnlock()

	peerIDs := make([]string, len(room.PeerOrder))
	copy(peerIDs, room.PeerOrder)
	return peerIDs
}
