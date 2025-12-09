package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/micr0-dev/lanparty"
)

const (
	version            = "v0.9"
	defaultServer      = "23.131.76.144"
	defaultTCPPort     = 7777
	defaultUDPPort     = 7778
	heartbeatInterval  = 10 * time.Second
	tapName            = "lanparty0"
	p2pPunchInterval   = 500 * time.Millisecond
	p2pPunchAttempts   = 10
	p2pKeepalive       = 2 * time.Second
	p2pTimeout         = 15 * time.Second
	reconnectDelay     = 2 * time.Second
	maxReconnectDelay  = 30 * time.Second
	pingHistorySize    = 5
)

// ANSI color codes
const (
	colorReset  = "\033[0m"
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorOrange = "\033[38;5;208m"
	colorRed    = "\033[31m"
	colorGray   = "\033[90m"
	colorBold   = "\033[1m"
)

func main() {
	// Subcommands
	hostCmd := flag.NewFlagSet("host", flag.ExitOnError)
	joinCmd := flag.NewFlagSet("join", flag.ExitOnError)

	// Host flags
	hostServer := hostCmd.String("server", defaultServer, "Relay server address")
	hostTCP := hostCmd.Int("tcp", defaultTCPPort, "Relay TCP port")
	hostUDP := hostCmd.Int("udp", defaultUDPPort, "Relay UDP port")

	// Join flags
	joinServer := joinCmd.String("server", defaultServer, "Relay server address")
	joinTCP := joinCmd.Int("tcp", defaultTCPPort, "Relay TCP port")
	joinUDP := joinCmd.Int("udp", defaultUDPPort, "Relay UDP port")

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "host":
		hostCmd.Parse(os.Args[2:])
		runClient(*hostServer, *hostTCP, *hostUDP, "")
	case "join":
		joinCmd.Parse(os.Args[2:])
		if joinCmd.NArg() < 1 {
			fmt.Println("Error: room code required")
			fmt.Println("Usage: lanparty join <ROOM-CODE>")
			os.Exit(1)
		}
		roomCode := joinCmd.Arg(0)
		runClient(*joinServer, *joinTCP, *joinUDP, roomCode)
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf("lanparty %s - Ephemeral virtual LAN for gaming\n", version)
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  lanparty host              Create a new room")
	fmt.Println("  lanparty join <ROOM-CODE>  Join an existing room")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Printf("  --server <addr>  Relay server address (default: %s)\n", defaultServer)
	fmt.Println("  --tcp <port>     Relay TCP port (default: 7777)")
	fmt.Println("  --udp <port>     Relay UDP port (default: 7778)")
}

func checkPrivileges() {
	if runtime.GOOS == "windows" {
		return
	}
	if os.Geteuid() != 0 {
		log.Fatal("Error: must run as root (sudo) to create network interface")
	}
}

// pingColor returns ANSI color based on ping latency
func pingColor(pingMs int64) string {
	if pingMs < 0 {
		return colorGray
	}
	if pingMs < 50 {
		return colorGreen
	}
	if pingMs < 100 {
		return colorYellow
	}
	if pingMs < 150 {
		return colorOrange
	}
	return colorRed
}

func runClient(server string, tcpPort, udpPort int, roomCode string) {
	checkPrivileges()

	tcpAddr := fmt.Sprintf("%s:%d", server, tcpPort)
	udpAddr := fmt.Sprintf("%s:%d", server, udpPort)

	// Main reconnection loop
	reconnectDelayCur := reconnectDelay
	isFirstConnect := true

	for {
		if !isFirstConnect {
			fmt.Printf("Reconnecting in %v...\n", reconnectDelayCur)
			time.Sleep(reconnectDelayCur)
			reconnectDelayCur *= 2
			if reconnectDelayCur > maxReconnectDelay {
				reconnectDelayCur = maxReconnectDelay
			}
		}
		isFirstConnect = false

		fmt.Println("Connecting...")
		shouldReconnect, newRoomCode := runSession(tcpAddr, udpAddr, roomCode)

		if !shouldReconnect {
			break
		}

		// Use the room code we got (important for host who didn't specify one)
		if newRoomCode != "" {
			roomCode = newRoomCode
		}

		// Reset delay on successful connection
		reconnectDelayCur = reconnectDelay
	}
}

func runSession(tcpAddr, udpAddr, roomCode string) (shouldReconnect bool, actualRoomCode string) {
	// Connect to relay server (TCP)
	tcpConn, err := net.DialTimeout("tcp", tcpAddr, 10*time.Second)
	if err != nil {
		fmt.Printf("Connection failed: %v\n", err)
		return true, roomCode
	}
	defer tcpConn.Close()

	// Send join request
	joinMsg := lanparty.EncodeJoinRoom(roomCode)
	if err := lanparty.WriteCtrlMessage(tcpConn, joinMsg); err != nil {
		fmt.Printf("Failed to join: %v\n", err)
		return true, roomCode
	}

	// Wait for response
	response, err := lanparty.ReadCtrlMessage(tcpConn)
	if err != nil {
		fmt.Printf("Failed to read response: %v\n", err)
		return true, roomCode
	}

	if response.Type == lanparty.CtrlError {
		errPayload := lanparty.DecodeError(response.Payload)
		fmt.Printf("Server error: %s\n", errPayload.Message)
		return false, roomCode // Don't reconnect on server errors like "room not found"
	}

	if response.Type != lanparty.CtrlRoomJoined {
		fmt.Printf("Unexpected response\n")
		return true, roomCode
	}

	roomInfo, err := lanparty.DecodeRoomJoined(response.Payload)
	if err != nil {
		fmt.Printf("Failed to decode room info\n")
		return true, roomCode
	}

	actualRoomCode = roomInfo.RoomCode

	fmt.Println()
	fmt.Println("=========================================")
	fmt.Printf("  Room:    %s%s%s\n", colorBold, roomInfo.RoomCode, colorReset)
	fmt.Printf("  Your IP: %s%s%s\n", colorBold, roomInfo.AssignedIP, colorReset)
	fmt.Println("=========================================")
	fmt.Println()
	if roomInfo.PeerCount > 0 {
		fmt.Printf("  %d peer(s) already in room\n\n", roomInfo.PeerCount)
	}
	fmt.Println("Share the room code with friends!")
	fmt.Printf("Press %sEnter%s to see peers, %sCtrl+C%s to leave.\n", colorBold, colorReset, colorBold, colorReset)
	fmt.Println()

	// Create TAP device
	tap, err := lanparty.NewTAPDevice(tapName)
	if err != nil {
		fmt.Printf("Failed to create network interface: %v\n", err)
		return false, actualRoomCode // Can't reconnect without TAP
	}
	defer tap.Close()

	// Configure TAP IP
	_, ipNet, err := net.ParseCIDR(roomInfo.NetworkCIDR)
	if err != nil {
		fmt.Printf("Invalid network config\n")
		return false, actualRoomCode
	}

	if err := tap.SetIPAddress(roomInfo.AssignedIP, ipNet); err != nil {
		fmt.Printf("Failed to configure interface: %v\n", err)
		return false, actualRoomCode
	}

	tap.SetMTU(1500)
	tap.SetUp()

	fmt.Printf("%sReady!%s\n\n", colorGreen, colorReset)

	// Create UDP socket
	udpLocalAddr, _ := net.ResolveUDPAddr("udp", ":0")
	udpConn, err := net.ListenUDP("udp", udpLocalAddr)
	if err != nil {
		fmt.Printf("Failed to create UDP socket\n")
		return true, actualRoomCode
	}
	defer udpConn.Close()

	relayAddr, _ := net.ResolveUDPAddr("udp", udpAddr)
	myID := roomInfo.AssignedIP.To4()[3]

	ctx := &clientContext{
		tcpConn:      tcpConn,
		udpConn:      udpConn,
		tap:          tap,
		roomCode:     roomInfo.RoomCode,
		myID:         myID,
		relayAddr:    relayAddr,
		peers:        make(map[uint8]*peerConnection),
		done:         make(chan struct{}),
		disconnected: make(chan struct{}),
	}

	// Register with relay
	initPacket := lanparty.EncodeUDPFrame(roomInfo.RoomCode, []byte{0})
	udpConn.WriteToUDP(initPacket, relayAddr)

	time.Sleep(100 * time.Millisecond)
	punchMsg := &lanparty.CtrlMessage{Type: lanparty.CtrlPunchReady}
	lanparty.WriteCtrlMessage(tcpConn, punchMsg)

	// Start goroutines
	var wg sync.WaitGroup
	wg.Add(5)
	go ctx.tapToNetwork(&wg)
	go ctx.networkToTap(&wg)
	go ctx.handleTCPMessages(&wg)
	go ctx.heartbeat(&wg)
	go ctx.inputHandler(&wg)

	// Wait for signal or disconnect
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case <-sigCh:
		fmt.Println("\nDisconnecting...")
		close(ctx.done)
		leaveMsg := &lanparty.CtrlMessage{Type: lanparty.CtrlLeaveRoom}
		lanparty.WriteCtrlMessage(tcpConn, leaveMsg)
		wg.Wait()
		fmt.Println("Disconnected.")
		return false, actualRoomCode

	case <-ctx.disconnected:
		fmt.Println("\nConnection lost!")
		close(ctx.done)
		wg.Wait()
		return true, actualRoomCode
	}
}

// peerConnection tracks P2P connection state for each peer
type peerConnection struct {
	info      lanparty.PeerInfo
	addr      *net.UDPAddr
	direct    bool
	lastSeen  time.Time
	punchSent int

	// Ping tracking
	lastPing    time.Time
	pingHistory []int64 // Last N ping measurements in ms
	avgPing     int64   // Rolling average

	mu sync.Mutex
}

func (p *peerConnection) recordPing(rtt time.Duration) {
	ms := rtt.Milliseconds()
	p.pingHistory = append(p.pingHistory, ms)
	if len(p.pingHistory) > pingHistorySize {
		p.pingHistory = p.pingHistory[1:]
	}

	// Calculate average
	var sum int64
	for _, v := range p.pingHistory {
		sum += v
	}
	p.avgPing = sum / int64(len(p.pingHistory))
}

type clientContext struct {
	tcpConn      net.Conn
	udpConn      *net.UDPConn
	tap          *lanparty.TAPDevice
	roomCode     string
	myID         uint8
	relayAddr    *net.UDPAddr
	peers        map[uint8]*peerConnection
	peersMu      sync.RWMutex
	done         chan struct{}
	disconnected chan struct{}
	disconnectOnce sync.Once
}

func (c *clientContext) triggerDisconnect() {
	c.disconnectOnce.Do(func() {
		close(c.disconnected)
	})
}

func (c *clientContext) addPeer(info lanparty.PeerInfo) {
	c.peersMu.Lock()
	defer c.peersMu.Unlock()

	if info.ID == c.myID {
		return
	}

	// Check if already exists
	if _, exists := c.peers[info.ID]; exists {
		return
	}

	addr, _ := net.ResolveUDPAddr("udp", info.PublicAddr)
	c.peers[info.ID] = &peerConnection{
		info:        info,
		addr:        addr,
		direct:      false,
		lastSeen:    time.Now(),
		pingHistory: make([]int64, 0, pingHistorySize),
		avgPing:     -1,
	}

	fmt.Printf("%s+%s %s joined\n", colorGreen, colorReset, info.VirtualIP)

	if addr != nil {
		go c.punchHole(info.ID)
	}
}

func (c *clientContext) removePeer(id uint8) {
	c.peersMu.Lock()
	defer c.peersMu.Unlock()

	if peer, exists := c.peers[id]; exists {
		fmt.Printf("%s-%s %s left\n", colorRed, colorReset, peer.info.VirtualIP)
		delete(c.peers, id)
	}
}

func (c *clientContext) punchHole(peerID uint8) {
	c.peersMu.RLock()
	peer, exists := c.peers[peerID]
	c.peersMu.RUnlock()

	if !exists || peer.addr == nil {
		return
	}

	punchPacket := lanparty.EncodePunchPacket(c.myID)

	for i := 0; i < p2pPunchAttempts; i++ {
		select {
		case <-c.done:
			return
		default:
		}

		peer.mu.Lock()
		if peer.direct {
			peer.mu.Unlock()
			return
		}
		peer.punchSent++
		peer.mu.Unlock()

		c.udpConn.WriteToUDP(punchPacket, peer.addr)
		time.Sleep(p2pPunchInterval)
	}
}

func (c *clientContext) markPeerDirect(peerID uint8, addr *net.UDPAddr) {
	c.peersMu.RLock()
	peer, exists := c.peers[peerID]
	c.peersMu.RUnlock()

	if !exists {
		return
	}

	peer.mu.Lock()
	wasRelay := !peer.direct
	peer.direct = true
	peer.addr = addr
	peer.lastSeen = time.Now()
	peer.mu.Unlock()

	if wasRelay {
		fmt.Printf("%s*%s %s %sdirect%s\n", colorGreen, colorReset, peer.info.VirtualIP, colorGreen, colorReset)
	}
}

func (c *clientContext) printPeerList() {
	c.peersMu.RLock()
	defer c.peersMu.RUnlock()

	if len(c.peers) == 0 {
		fmt.Printf("\n%sNo peers connected%s\n\n", colorGray, colorReset)
		return
	}

	fmt.Println()
	fmt.Printf("%sPeers:%s\n", colorBold, colorReset)
	for _, peer := range c.peers {
		peer.mu.Lock()
		mode := "relay"
		modeColor := colorYellow
		if peer.direct {
			mode = "direct"
			modeColor = colorGreen
		}

		pingStr := "--"
		pingCol := colorGray
		if peer.avgPing >= 0 {
			pingStr = fmt.Sprintf("%dms", peer.avgPing)
			pingCol = pingColor(peer.avgPing)
		}

		fmt.Printf("  %s  %s%4s%s  %s%s%s\n",
			peer.info.VirtualIP,
			pingCol, pingStr, colorReset,
			modeColor, mode, colorReset)
		peer.mu.Unlock()
	}
	fmt.Println()
}

func (c *clientContext) inputHandler(wg *sync.WaitGroup) {
	defer wg.Done()

	reader := bufio.NewReader(os.Stdin)
	inputCh := make(chan struct{})

	// Read input in separate goroutine
	go func() {
		for {
			reader.ReadString('\n')
			select {
			case inputCh <- struct{}{}:
			default:
			}
		}
	}()

	for {
		select {
		case <-c.done:
			return
		case <-inputCh:
			c.printPeerList()
		}
	}
}

func (c *clientContext) tapToNetwork(wg *sync.WaitGroup) {
	defer wg.Done()
	buf := make([]byte, lanparty.MaxFrameSize)

	for {
		select {
		case <-c.done:
			return
		default:
		}

		n, err := c.tap.Read(buf)
		if err != nil {
			select {
			case <-c.done:
				return
			default:
				return
			}
		}

		if n == 0 {
			continue
		}

		frame := buf[:n]

		c.peersMu.RLock()
		for _, peer := range c.peers {
			peer.mu.Lock()
			if peer.direct && peer.addr != nil {
				packet := lanparty.EncodeP2PFrame(c.myID, frame)
				c.udpConn.WriteToUDP(packet, peer.addr)
			}
			peer.mu.Unlock()
		}
		c.peersMu.RUnlock()

		packet := lanparty.EncodeUDPFrame(c.roomCode, frame)
		c.udpConn.WriteToUDP(packet, c.relayAddr)
	}
}

func (c *clientContext) networkToTap(wg *sync.WaitGroup) {
	defer wg.Done()
	buf := make([]byte, lanparty.MaxFrameSize+64)

	for {
		select {
		case <-c.done:
			return
		default:
		}

		c.udpConn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, addr, err := c.udpConn.ReadFromUDP(buf)
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}
			select {
			case <-c.done:
				return
			default:
				return
			}
		}

		if n == 0 {
			continue
		}

		packet := buf[:n]
		packetType := lanparty.GetPacketType(packet)

		switch packetType {
		case lanparty.UDPPacketPunch:
			senderID, err := lanparty.DecodePunchPacket(packet)
			if err == nil {
				c.markPeerDirect(senderID, addr)
				punchBack := lanparty.EncodePunchPacket(c.myID)
				c.udpConn.WriteToUDP(punchBack, addr)
			}

		case lanparty.UDPPacketPing:
			if len(packet) >= 10 {
				senderID := packet[1]
				c.updatePeerSeen(senderID)
				// Echo back the timestamp
				pong := make([]byte, 10)
				pong[0] = lanparty.UDPPacketPong
				pong[1] = c.myID
				copy(pong[2:], packet[2:10])
				c.udpConn.WriteToUDP(pong, addr)
			}

		case lanparty.UDPPacketPong:
			if len(packet) >= 10 {
				senderID := packet[1]
				// Extract timestamp and calculate RTT
				var sentTime int64
				for i := 0; i < 8; i++ {
					sentTime |= int64(packet[2+i]) << (i * 8)
				}
				rtt := time.Duration(time.Now().UnixNano() - sentTime)
				c.recordPeerPing(senderID, rtt)
				c.updatePeerSeen(senderID)
			}

		case lanparty.UDPPacketData:
			var frame []byte
			if addr.String() == c.relayAddr.String() {
				frame = packet
			} else {
				senderID, frameData, err := lanparty.DecodeP2PFrame(packet)
				if err != nil {
					continue
				}
				frame = frameData
				c.updatePeerSeen(senderID)
				c.markPeerDirect(senderID, addr)
			}

			if len(frame) > 0 {
				c.tap.Write(frame)
			}

		default:
			if addr.String() == c.relayAddr.String() && len(packet) > 0 {
				c.tap.Write(packet)
			}
		}
	}
}

func (c *clientContext) updatePeerSeen(peerID uint8) {
	c.peersMu.RLock()
	peer, exists := c.peers[peerID]
	c.peersMu.RUnlock()

	if exists {
		peer.mu.Lock()
		peer.lastSeen = time.Now()
		peer.mu.Unlock()
	}
}

func (c *clientContext) recordPeerPing(peerID uint8, rtt time.Duration) {
	c.peersMu.RLock()
	peer, exists := c.peers[peerID]
	c.peersMu.RUnlock()

	if exists {
		peer.mu.Lock()
		peer.recordPing(rtt)
		peer.mu.Unlock()
	}
}

var tcpFailCount atomic.Int32

func (c *clientContext) handleTCPMessages(wg *sync.WaitGroup) {
	defer wg.Done()

	for {
		select {
		case <-c.done:
			return
		default:
		}

		c.tcpConn.SetReadDeadline(time.Now().Add(1 * time.Second))
		msg, err := lanparty.ReadCtrlMessage(c.tcpConn)
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}
			select {
			case <-c.done:
				return
			default:
				c.triggerDisconnect()
				return
			}
		}

		switch msg.Type {
		case lanparty.CtrlPeerList:
			peers, err := lanparty.DecodePeerList(msg.Payload)
			if err != nil {
				continue
			}
			for _, p := range peers {
				c.addPeer(p)
			}

		case lanparty.CtrlPeerJoined:
			info, err := lanparty.DecodePeerJoined(msg.Payload)
			if err != nil {
				continue
			}
			c.addPeer(*info)

		case lanparty.CtrlPeerLeft:
			id, err := lanparty.DecodePeerLeft(msg.Payload)
			if err != nil {
				continue
			}
			c.removePeer(id)

		case lanparty.CtrlHeartbeatAck:
			tcpFailCount.Store(0)
		}
	}
}

func (c *clientContext) heartbeat(wg *sync.WaitGroup) {
	defer wg.Done()
	ticker := time.NewTicker(heartbeatInterval)
	keepaliveTicker := time.NewTicker(p2pKeepalive)
	defer ticker.Stop()
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-c.done:
			return

		case <-ticker.C:
			msg := &lanparty.CtrlMessage{Type: lanparty.CtrlHeartbeat}
			c.tcpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := lanparty.WriteCtrlMessage(c.tcpConn, msg); err != nil {
				if tcpFailCount.Add(1) >= 3 {
					c.triggerDisconnect()
					return
				}
			}

		case <-keepaliveTicker.C:
			c.peersMu.RLock()
			for _, peer := range c.peers {
				peer.mu.Lock()
				if peer.direct && peer.addr != nil {
					if time.Since(peer.lastSeen) > p2pTimeout {
						peer.direct = false
						fmt.Printf("%s*%s %s %srelay%s\n", colorYellow, colorReset, peer.info.VirtualIP, colorYellow, colorReset)
					} else {
						// Send ping with timestamp
						ping := make([]byte, 10)
						ping[0] = lanparty.UDPPacketPing
						ping[1] = c.myID
						now := time.Now().UnixNano()
						for i := 0; i < 8; i++ {
							ping[2+i] = byte(now >> (i * 8))
						}
						peer.lastPing = time.Now()
						c.udpConn.WriteToUDP(ping, peer.addr)
					}
				}
				peer.mu.Unlock()
			}
			c.peersMu.RUnlock()
		}
	}
}
