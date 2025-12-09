package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/micr0-dev/lanparty"
)

const (
	defaultTCPPort   = 7777
	defaultUDPPort   = 7778
	maxPeersPerRoom  = 16
	heartbeatTimeout = 30 * time.Second
	networkPrefix    = "10.42.0"
)

// Peer represents a connected client
type Peer struct {
	ID       uint8
	IP       net.IP       // Assigned virtual IP (10.42.0.x)
	TCPConn  net.Conn     // Control connection
	UDPAddr  *net.UDPAddr // Data endpoint (public address for P2P)
	LastSeen time.Time
	mu       sync.Mutex
}

// Room represents a virtual LAN room
type Room struct {
	Code      string
	Peers     map[uint8]*Peer // ID -> Peer
	NextID    uint8
	mu        sync.RWMutex
	CreatedAt time.Time
}

// Server is the relay server
type Server struct {
	tcpListener net.Listener
	udpConn     *net.UDPConn
	rooms       map[string]*Room
	roomsMu     sync.RWMutex

	// Map UDP addresses to room+peer for fast lookup
	udpPeers   map[string]*udpPeerInfo
	udpPeersMu sync.RWMutex
}

type udpPeerInfo struct {
	room *Room
	peer *Peer
}

func main() {
	tcpPort := flag.Int("tcp", defaultTCPPort, "TCP port for control connections")
	udpPort := flag.Int("udp", defaultUDPPort, "UDP port for data relay")
	flag.Parse()

	server := &Server{
		rooms:    make(map[string]*Room),
		udpPeers: make(map[string]*udpPeerInfo),
	}

	// Start TCP listener
	tcpAddr := fmt.Sprintf(":%d", *tcpPort)
	listener, err := net.Listen("tcp", tcpAddr)
	if err != nil {
		log.Fatalf("Failed to listen on TCP %s: %v", tcpAddr, err)
	}
	server.tcpListener = listener
	log.Printf("TCP control server listening on %s", tcpAddr)

	// Start UDP listener
	udpAddr := fmt.Sprintf(":%d", *udpPort)
	udpNetAddr, err := net.ResolveUDPAddr("udp", udpAddr)
	if err != nil {
		log.Fatalf("Failed to resolve UDP address: %v", err)
	}
	udpConn, err := net.ListenUDP("udp", udpNetAddr)
	if err != nil {
		log.Fatalf("Failed to listen on UDP %s: %v", udpAddr, err)
	}
	server.udpConn = udpConn
	log.Printf("UDP relay listening on %s", udpAddr)

	// Start goroutines
	go server.acceptTCP()
	go server.handleUDP()
	go server.cleanupRoutine()

	// Wait for shutdown signal
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	log.Println("Shutting down...")
	server.tcpListener.Close()
	server.udpConn.Close()
}

func (s *Server) acceptTCP() {
	for {
		conn, err := s.tcpListener.Accept()
		if err != nil {
			log.Printf("Accept error: %v", err)
			return
		}
		go s.handleTCPClient(conn)
	}
}

func (s *Server) handleTCPClient(conn net.Conn) {
	defer conn.Close()
	remoteAddr := conn.RemoteAddr().String()
	log.Printf("[TCP] New connection from %s", remoteAddr)

	var currentRoom *Room
	var currentPeer *Peer

	defer func() {
		if currentRoom != nil && currentPeer != nil {
			s.removePeerFromRoom(currentRoom, currentPeer)
		}
	}()

	for {
		conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
		msg, err := lanparty.ReadCtrlMessage(conn)
		if err != nil {
			log.Printf("[TCP] %s: read error: %v", remoteAddr, err)
			return
		}

		switch msg.Type {
		case lanparty.CtrlJoinRoom:
			payload := lanparty.DecodeJoinRoom(msg.Payload)
			roomCode := lanparty.NormalizeRoomCode(payload.RoomCode)

			var room *Room
			var peer *Peer
			var err error

			if roomCode == "" {
				// Create new room
				room, peer, err = s.createRoom(conn)
			} else {
				// Join existing room
				room, peer, err = s.joinRoom(roomCode, conn)
			}

			if err != nil {
				log.Printf("[TCP] %s: join failed: %v", remoteAddr, err)
				errMsg := lanparty.EncodeError(lanparty.ErrRoomNotFound, err.Error())
				lanparty.WriteCtrlMessage(conn, errMsg)
				return
			}

			currentRoom = room
			currentPeer = peer

			// Send success response
			response := lanparty.EncodeRoomJoined(
				room.Code,
				peer.IP,
				fmt.Sprintf("%s.0/24", networkPrefix),
				uint8(len(room.Peers)-1),
			)
			if err := lanparty.WriteCtrlMessage(conn, response); err != nil {
				log.Printf("[TCP] %s: write error: %v", remoteAddr, err)
				return
			}

			log.Printf("[TCP] %s joined room %s as %s (peer #%d)", remoteAddr, room.Code, peer.IP, peer.ID)

		case lanparty.CtrlHeartbeat:
			if currentPeer != nil {
				currentPeer.mu.Lock()
				currentPeer.LastSeen = time.Now()
				currentPeer.mu.Unlock()
			}
			ack := &lanparty.CtrlMessage{Type: lanparty.CtrlHeartbeatAck}
			lanparty.WriteCtrlMessage(conn, ack)

		case lanparty.CtrlPunchReady:
			// Client is ready for hole punching, send them the peer list
			if currentRoom != nil && currentPeer != nil {
				s.sendPeerList(conn, currentRoom, currentPeer)
			}

		case lanparty.CtrlLeaveRoom:
			log.Printf("[TCP] %s leaving room", remoteAddr)
			return
		}
	}
}

func (s *Server) sendPeerList(conn net.Conn, room *Room, excludePeer *Peer) {
	room.mu.RLock()
	defer room.mu.RUnlock()

	peers := make([]lanparty.PeerInfo, 0, len(room.Peers))
	for _, peer := range room.Peers {
		if peer.ID == excludePeer.ID {
			continue
		}
		peer.mu.Lock()
		addr := ""
		if peer.UDPAddr != nil {
			addr = peer.UDPAddr.String()
		}
		peer.mu.Unlock()

		peers = append(peers, lanparty.PeerInfo{
			ID:         peer.ID,
			VirtualIP:  peer.IP,
			PublicAddr: addr,
		})
	}

	msg := lanparty.EncodePeerList(peers)
	lanparty.WriteCtrlMessage(conn, msg)
	log.Printf("[TCP] Sent peer list (%d peers) to peer %d", len(peers), excludePeer.ID)
}

func (s *Server) notifyPeerJoined(room *Room, newPeer *Peer) {
	room.mu.RLock()
	defer room.mu.RUnlock()

	newPeer.mu.Lock()
	addr := ""
	if newPeer.UDPAddr != nil {
		addr = newPeer.UDPAddr.String()
	}
	newPeer.mu.Unlock()

	info := lanparty.PeerInfo{
		ID:         newPeer.ID,
		VirtualIP:  newPeer.IP,
		PublicAddr: addr,
	}
	msg := lanparty.EncodePeerJoined(info)

	for _, peer := range room.Peers {
		if peer.ID == newPeer.ID {
			continue
		}
		lanparty.WriteCtrlMessage(peer.TCPConn, msg)
	}
}

func (s *Server) notifyPeerLeft(room *Room, leftPeer *Peer) {
	room.mu.RLock()
	defer room.mu.RUnlock()

	msg := lanparty.EncodePeerLeft(leftPeer.ID)
	for _, peer := range room.Peers {
		if peer.ID == leftPeer.ID {
			continue
		}
		lanparty.WriteCtrlMessage(peer.TCPConn, msg)
	}
}

func (s *Server) createRoom(conn net.Conn) (*Room, *Peer, error) {
	s.roomsMu.Lock()
	defer s.roomsMu.Unlock()

	// Generate unique room code
	var code string
	for i := 0; i < 100; i++ {
		code = lanparty.GenerateRoomCode()
		if _, exists := s.rooms[code]; !exists {
			break
		}
	}

	room := &Room{
		Code:      code,
		Peers:     make(map[uint8]*Peer),
		NextID:    1, // Start at 1, so IPs are 10.42.0.1, .2, etc.
		CreatedAt: time.Now(),
	}

	peer := &Peer{
		ID:       room.NextID,
		IP:       net.ParseIP(fmt.Sprintf("%s.%d", networkPrefix, room.NextID)),
		TCPConn:  conn,
		LastSeen: time.Now(),
	}
	room.Peers[peer.ID] = peer
	room.NextID++

	s.rooms[code] = room

	log.Printf("[Room] Created room %s", code)
	return room, peer, nil
}

func (s *Server) joinRoom(code string, conn net.Conn) (*Room, *Peer, error) {
	s.roomsMu.Lock()
	defer s.roomsMu.Unlock()

	room, exists := s.rooms[code]
	if !exists {
		return nil, nil, fmt.Errorf("room %s not found", code)
	}

	room.mu.Lock()
	defer room.mu.Unlock()

	if len(room.Peers) >= maxPeersPerRoom {
		return nil, nil, fmt.Errorf("room %s is full", code)
	}

	// Find next available ID
	for room.NextID <= 254 {
		if _, exists := room.Peers[room.NextID]; !exists {
			break
		}
		room.NextID++
	}

	if room.NextID > 254 {
		return nil, nil, fmt.Errorf("no available IDs in room")
	}

	peer := &Peer{
		ID:       room.NextID,
		IP:       net.ParseIP(fmt.Sprintf("%s.%d", networkPrefix, room.NextID)),
		TCPConn:  conn,
		LastSeen: time.Now(),
	}
	room.Peers[peer.ID] = peer
	room.NextID++

	log.Printf("[Room] Peer joined room %s (now %d peers)", code, len(room.Peers))
	return room, peer, nil
}

func (s *Server) removePeerFromRoom(room *Room, peer *Peer) {
	// Notify others first (before removing)
	s.notifyPeerLeft(room, peer)

	room.mu.Lock()
	delete(room.Peers, peer.ID)
	peerCount := len(room.Peers)
	room.mu.Unlock()

	// Remove UDP mapping
	if peer.UDPAddr != nil {
		s.udpPeersMu.Lock()
		delete(s.udpPeers, peer.UDPAddr.String())
		s.udpPeersMu.Unlock()
	}

	log.Printf("[Room] Peer %s left room %s (%d remaining)", peer.IP, room.Code, peerCount)

	// Clean up empty room
	if peerCount == 0 {
		s.roomsMu.Lock()
		delete(s.rooms, room.Code)
		s.roomsMu.Unlock()
		log.Printf("[Room] Deleted empty room %s", room.Code)
	}
}

func (s *Server) handleUDP() {
	buf := make([]byte, lanparty.MaxFrameSize+64)

	for {
		n, addr, err := s.udpConn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("[UDP] Read error: %v", err)
			return
		}

		if n < 1 {
			continue
		}

		packetType := lanparty.GetPacketType(buf[:n])

		// Handle different packet types
		switch packetType {
		case lanparty.UDPPacketData:
			s.handleDataPacket(buf[:n], addr)
		case lanparty.UDPPacketPunch:
			// Hole punch packets just need to establish NAT mapping
			// We don't need to do anything special with them
			s.registerUDPPeer(buf[:n], addr)
		default:
			// Unknown packet type, try to handle as data
			s.handleDataPacket(buf[:n], addr)
		}
	}
}

func (s *Server) registerUDPPeer(packet []byte, addr *net.UDPAddr) {
	if len(packet) < 3 {
		return
	}

	roomCode, _, err := lanparty.DecodeUDPFrame(packet)
	if err != nil {
		return
	}

	s.roomsMu.RLock()
	room, roomExists := s.rooms[roomCode]
	s.roomsMu.RUnlock()

	if !roomExists {
		return
	}

	// Find peer by TCP connection's remote IP
	room.mu.RLock()
	var foundPeer *Peer
	for _, p := range room.Peers {
		tcpHost, _, _ := net.SplitHostPort(p.TCPConn.RemoteAddr().String())
		udpHost, _, _ := net.SplitHostPort(addr.String())
		if tcpHost == udpHost && p.UDPAddr == nil {
			foundPeer = p
			break
		}
	}
	room.mu.RUnlock()

	if foundPeer == nil {
		return
	}

	// Register UDP address
	foundPeer.mu.Lock()
	foundPeer.UDPAddr = addr
	foundPeer.mu.Unlock()

	s.udpPeersMu.Lock()
	s.udpPeers[addr.String()] = &udpPeerInfo{room: room, peer: foundPeer}
	s.udpPeersMu.Unlock()

	log.Printf("[UDP] Registered %s for peer %s in room %s", addr, foundPeer.IP, roomCode)

	// Notify other peers about this peer's public address
	go s.notifyPeerJoined(room, foundPeer)
}

func (s *Server) handleDataPacket(packet []byte, addr *net.UDPAddr) {
	roomCode, frame, err := lanparty.DecodeUDPFrame(packet)
	if err != nil {
		return
	}

	// Find or register this UDP peer
	s.udpPeersMu.RLock()
	info, known := s.udpPeers[addr.String()]
	s.udpPeersMu.RUnlock()

	if !known {
		// Try to register this peer
		s.registerUDPPeer(packet, addr)

		s.udpPeersMu.RLock()
		info, known = s.udpPeers[addr.String()]
		s.udpPeersMu.RUnlock()

		if !known {
			return
		}
	}

	// Verify room code matches
	if info.room.Code != roomCode {
		return
	}

	// Broadcast frame to all other peers in the room
	info.room.mu.RLock()
	for _, peer := range info.room.Peers {
		if peer.ID == info.peer.ID {
			continue // Don't send back to sender
		}
		peer.mu.Lock()
		if peer.UDPAddr != nil {
			// Send raw frame (no room code needed for outbound)
			s.udpConn.WriteToUDP(frame, peer.UDPAddr)
		}
		peer.mu.Unlock()
	}
	info.room.mu.RUnlock()
}

func (s *Server) cleanupRoutine() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		now := time.Now()
		s.roomsMu.RLock()
		roomsCopy := make([]*Room, 0, len(s.rooms))
		for _, room := range s.rooms {
			roomsCopy = append(roomsCopy, room)
		}
		s.roomsMu.RUnlock()

		for _, room := range roomsCopy {
			room.mu.RLock()
			var stalePeers []*Peer
			for _, peer := range room.Peers {
				peer.mu.Lock()
				if now.Sub(peer.LastSeen) > heartbeatTimeout {
					stalePeers = append(stalePeers, peer)
				}
				peer.mu.Unlock()
			}
			room.mu.RUnlock()

			for _, peer := range stalePeers {
				log.Printf("[Cleanup] Removing stale peer %s from room %s", peer.IP, room.Code)
				peer.TCPConn.Close()
				s.removePeerFromRoom(room, peer)
			}
		}
	}
}
