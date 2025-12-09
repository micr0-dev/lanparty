package lanparty

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
)

// Protocol constants
const (
	MaxFrameSize = 1500 + 14 // MTU + Ethernet header
	MaxRoomCode  = 32
)

// Control message types (TCP)
type CtrlMsgType uint8

const (
	CtrlJoinRoom CtrlMsgType = iota + 1
	CtrlLeaveRoom
	CtrlRoomJoined
	CtrlRoomCreated
	CtrlError
	CtrlHeartbeat
	CtrlHeartbeatAck
	CtrlPeerJoined  // Server tells client about a new peer
	CtrlPeerLeft    // Server tells client a peer left
	CtrlPeerList    // Server sends full peer list
	CtrlPunchReady  // Client tells server it's ready for hole punching
)

// CtrlMessage is a TCP control message
type CtrlMessage struct {
	Type    CtrlMsgType
	Payload []byte
}

// JoinRoomPayload is sent by client to join/create a room
type JoinRoomPayload struct {
	RoomCode string // Empty = create new room
}

// RoomJoinedPayload is sent by server when client joins
type RoomJoinedPayload struct {
	RoomCode    string
	AssignedIP  net.IP // The IP assigned to this peer (e.g., 10.42.0.2)
	NetworkCIDR string // The network CIDR (e.g., 10.42.0.0/24)
	PeerCount   uint8  // Number of peers already in room
}

// PeerInfo represents a peer's connection info for P2P
type PeerInfo struct {
	ID       uint8
	VirtualIP net.IP   // 10.42.0.x
	PublicAddr string  // Public IP:port for UDP hole punching
}

// ErrorPayload contains error information
type ErrorPayload struct {
	Code    uint8
	Message string
}

// Error codes
const (
	ErrRoomNotFound uint8 = iota + 1
	ErrRoomFull
	ErrInvalidCode
	ErrInternal
)

// WriteCtrlMessage writes a control message to a writer
func WriteCtrlMessage(w io.Writer, msg *CtrlMessage) error {
	// Format: [type:1][length:2][payload:N]
	header := make([]byte, 3)
	header[0] = byte(msg.Type)
	binary.BigEndian.PutUint16(header[1:], uint16(len(msg.Payload)))

	if _, err := w.Write(header); err != nil {
		return err
	}
	if len(msg.Payload) > 0 {
		if _, err := w.Write(msg.Payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadCtrlMessage reads a control message from a reader
func ReadCtrlMessage(r io.Reader) (*CtrlMessage, error) {
	header := make([]byte, 3)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, err
	}

	msg := &CtrlMessage{
		Type: CtrlMsgType(header[0]),
	}

	length := binary.BigEndian.Uint16(header[1:])
	if length > 0 {
		msg.Payload = make([]byte, length)
		if _, err := io.ReadFull(r, msg.Payload); err != nil {
			return nil, err
		}
	}

	return msg, nil
}

// EncodeJoinRoom creates a join room message
func EncodeJoinRoom(roomCode string) *CtrlMessage {
	return &CtrlMessage{
		Type:    CtrlJoinRoom,
		Payload: []byte(roomCode),
	}
}

// DecodeJoinRoom decodes a join room payload
func DecodeJoinRoom(payload []byte) JoinRoomPayload {
	return JoinRoomPayload{
		RoomCode: string(payload),
	}
}

// EncodeRoomJoined creates a room joined response
func EncodeRoomJoined(roomCode string, assignedIP net.IP, networkCIDR string, peerCount uint8) *CtrlMessage {
	// Format: [ip:4][cidr_len:1][cidr:N][code_len:1][code:N][peer_count:1]
	ip4 := assignedIP.To4()
	if ip4 == nil {
		ip4 = make([]byte, 4)
	}

	cidrBytes := []byte(networkCIDR)
	codeBytes := []byte(roomCode)

	payload := make([]byte, 4+1+len(cidrBytes)+1+len(codeBytes)+1)
	copy(payload[0:4], ip4)
	payload[4] = byte(len(cidrBytes))
	copy(payload[5:5+len(cidrBytes)], cidrBytes)
	payload[5+len(cidrBytes)] = byte(len(codeBytes))
	copy(payload[6+len(cidrBytes):], codeBytes)
	payload[len(payload)-1] = peerCount

	return &CtrlMessage{
		Type:    CtrlRoomJoined,
		Payload: payload,
	}
}

// DecodeRoomJoined decodes a room joined payload
func DecodeRoomJoined(payload []byte) (*RoomJoinedPayload, error) {
	if len(payload) < 7 {
		return nil, errors.New("payload too short")
	}

	ip := net.IP(payload[0:4])
	cidrLen := int(payload[4])
	if len(payload) < 6+cidrLen {
		return nil, errors.New("payload too short for CIDR")
	}
	cidr := string(payload[5 : 5+cidrLen])

	codeLen := int(payload[5+cidrLen])
	if len(payload) < 7+cidrLen+codeLen {
		return nil, errors.New("payload too short for room code")
	}
	code := string(payload[6+cidrLen : 6+cidrLen+codeLen])
	peerCount := payload[len(payload)-1]

	return &RoomJoinedPayload{
		RoomCode:    code,
		AssignedIP:  ip,
		NetworkCIDR: cidr,
		PeerCount:   peerCount,
	}, nil
}

// EncodePeerList encodes a list of peers for P2P discovery
func EncodePeerList(peers []PeerInfo) *CtrlMessage {
	// Format: [count:1][peer1...peerN]
	// Each peer: [id:1][ip:4][addr_len:1][addr:N]
	size := 1
	for _, p := range peers {
		size += 1 + 4 + 1 + len(p.PublicAddr)
	}

	payload := make([]byte, size)
	payload[0] = byte(len(peers))
	offset := 1

	for _, p := range peers {
		payload[offset] = p.ID
		offset++
		ip4 := p.VirtualIP.To4()
		if ip4 == nil {
			ip4 = make([]byte, 4)
		}
		copy(payload[offset:offset+4], ip4)
		offset += 4
		payload[offset] = byte(len(p.PublicAddr))
		offset++
		copy(payload[offset:], p.PublicAddr)
		offset += len(p.PublicAddr)
	}

	return &CtrlMessage{
		Type:    CtrlPeerList,
		Payload: payload,
	}
}

// DecodePeerList decodes a peer list message
func DecodePeerList(payload []byte) ([]PeerInfo, error) {
	if len(payload) < 1 {
		return nil, errors.New("payload too short")
	}

	count := int(payload[0])
	peers := make([]PeerInfo, 0, count)
	offset := 1

	for i := 0; i < count; i++ {
		if offset+6 > len(payload) {
			return nil, errors.New("payload too short for peer")
		}
		id := payload[offset]
		offset++
		ip := net.IP(payload[offset : offset+4])
		offset += 4
		addrLen := int(payload[offset])
		offset++
		if offset+addrLen > len(payload) {
			return nil, errors.New("payload too short for peer address")
		}
		addr := string(payload[offset : offset+addrLen])
		offset += addrLen

		peers = append(peers, PeerInfo{
			ID:        id,
			VirtualIP: ip,
			PublicAddr: addr,
		})
	}

	return peers, nil
}

// EncodePeerJoined creates a peer joined notification
func EncodePeerJoined(peer PeerInfo) *CtrlMessage {
	// Format: [id:1][ip:4][addr_len:1][addr:N]
	ip4 := peer.VirtualIP.To4()
	if ip4 == nil {
		ip4 = make([]byte, 4)
	}
	payload := make([]byte, 1+4+1+len(peer.PublicAddr))
	payload[0] = peer.ID
	copy(payload[1:5], ip4)
	payload[5] = byte(len(peer.PublicAddr))
	copy(payload[6:], peer.PublicAddr)

	return &CtrlMessage{
		Type:    CtrlPeerJoined,
		Payload: payload,
	}
}

// DecodePeerJoined decodes a peer joined message
func DecodePeerJoined(payload []byte) (*PeerInfo, error) {
	if len(payload) < 6 {
		return nil, errors.New("payload too short")
	}
	id := payload[0]
	ip := net.IP(payload[1:5])
	addrLen := int(payload[5])
	if len(payload) < 6+addrLen {
		return nil, errors.New("payload too short for address")
	}
	addr := string(payload[6 : 6+addrLen])

	return &PeerInfo{
		ID:        id,
		VirtualIP: ip,
		PublicAddr: addr,
	}, nil
}

// EncodePeerLeft creates a peer left notification
func EncodePeerLeft(peerID uint8) *CtrlMessage {
	return &CtrlMessage{
		Type:    CtrlPeerLeft,
		Payload: []byte{peerID},
	}
}

// DecodePeerLeft decodes a peer left message
func DecodePeerLeft(payload []byte) (uint8, error) {
	if len(payload) < 1 {
		return 0, errors.New("payload too short")
	}
	return payload[0], nil
}

// EncodeError creates an error message
func EncodeError(code uint8, message string) *CtrlMessage {
	payload := make([]byte, 1+len(message))
	payload[0] = code
	copy(payload[1:], message)

	return &CtrlMessage{
		Type:    CtrlError,
		Payload: payload,
	}
}

// DecodeError decodes an error payload
func DecodeError(payload []byte) ErrorPayload {
	if len(payload) < 1 {
		return ErrorPayload{Code: ErrInternal, Message: "unknown error"}
	}
	return ErrorPayload{
		Code:    payload[0],
		Message: string(payload[1:]),
	}
}

// UDP packet types
const (
	UDPPacketData  uint8 = 0x01 // Ethernet frame data
	UDPPacketPunch uint8 = 0x02 // Hole punch packet
	UDPPacketPing  uint8 = 0x03 // P2P keepalive ping
	UDPPacketPong  uint8 = 0x04 // P2P keepalive pong
)

// EncodeUDPFrame wraps an Ethernet frame for UDP transmission (to relay)
// Format: [type:1][room_code_len:1][room_code:N][frame:M]
func EncodeUDPFrame(roomCode string, frame []byte) []byte {
	codeBytes := []byte(roomCode)
	packet := make([]byte, 1+1+len(codeBytes)+len(frame))
	packet[0] = UDPPacketData
	packet[1] = byte(len(codeBytes))
	copy(packet[2:2+len(codeBytes)], codeBytes)
	copy(packet[2+len(codeBytes):], frame)
	return packet
}

// DecodeUDPFrame extracts room code and Ethernet frame from UDP packet
func DecodeUDPFrame(packet []byte) (roomCode string, frame []byte, err error) {
	if len(packet) < 3 {
		return "", nil, errors.New("packet too short")
	}

	// Skip type byte
	codeLen := int(packet[1])
	if len(packet) < 2+codeLen {
		return "", nil, errors.New("packet too short for room code")
	}

	roomCode = string(packet[2 : 2+codeLen])
	frame = packet[2+codeLen:]
	return roomCode, frame, nil
}

// EncodeP2PFrame wraps an Ethernet frame for direct P2P transmission
// Format: [type:1][sender_id:1][frame:N]
func EncodeP2PFrame(senderID uint8, frame []byte) []byte {
	packet := make([]byte, 2+len(frame))
	packet[0] = UDPPacketData
	packet[1] = senderID
	copy(packet[2:], frame)
	return packet
}

// DecodeP2PFrame extracts sender ID and frame from P2P packet
func DecodeP2PFrame(packet []byte) (senderID uint8, frame []byte, err error) {
	if len(packet) < 2 {
		return 0, nil, errors.New("packet too short")
	}
	return packet[1], packet[2:], nil
}

// EncodePunchPacket creates a hole punch packet
// Format: [type:1][sender_id:1][magic:4]
func EncodePunchPacket(senderID uint8) []byte {
	packet := make([]byte, 6)
	packet[0] = UDPPacketPunch
	packet[1] = senderID
	// Magic bytes to identify punch packets
	packet[2] = 'L'
	packet[3] = 'A'
	packet[4] = 'N'
	packet[5] = 'P'
	return packet
}

// IsPunchPacket checks if a packet is a hole punch packet
func IsPunchPacket(packet []byte) bool {
	return len(packet) >= 6 && packet[0] == UDPPacketPunch &&
		packet[2] == 'L' && packet[3] == 'A' && packet[4] == 'N' && packet[5] == 'P'
}

// DecodePunchPacket extracts sender ID from punch packet
func DecodePunchPacket(packet []byte) (senderID uint8, err error) {
	if !IsPunchPacket(packet) {
		return 0, errors.New("not a punch packet")
	}
	return packet[1], nil
}

// EncodePingPacket creates a P2P keepalive ping
func EncodePingPacket(senderID uint8) []byte {
	return []byte{UDPPacketPing, senderID}
}

// EncodePongPacket creates a P2P keepalive pong
func EncodePongPacket(senderID uint8) []byte {
	return []byte{UDPPacketPong, senderID}
}

// GetPacketType returns the type of a UDP packet
func GetPacketType(packet []byte) uint8 {
	if len(packet) < 1 {
		return 0
	}
	return packet[0]
}
