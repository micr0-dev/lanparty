//go:build windows

package lanparty

import (
	"fmt"
	"net"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Wintun DLL and function pointers
var (
	wintunDLL               *windows.DLL
	wintunCreateAdapter     *windows.Proc
	wintunCloseAdapter      *windows.Proc
	wintunStartSession      *windows.Proc
	wintunEndSession        *windows.Proc
	wintunGetReadWaitEvent  *windows.Proc
	wintunReceivePacket     *windows.Proc
	wintunReleaseReceivePacket *windows.Proc
	wintunAllocateSendPacket   *windows.Proc
	wintunSendPacket        *windows.Proc
	wintunGetAdapterLUID    *windows.Proc
	wintunOnce              sync.Once
	wintunErr               error
)

const (
	wintunRingCapacity = 0x400000 // 4MB ring buffer
)

// LUID represents a network adapter LUID
type LUID struct {
	LowPart  uint32
	HighPart int32
}

// TAPDevice represents a Wintun adapter on Windows
type TAPDevice struct {
	adapter uintptr
	session uintptr
	name    string
	ip      net.IP
	cidr    *net.IPNet
	luid    LUID
	readEvent windows.Handle
}

func loadWintun() error {
	wintunOnce.Do(func() {
		wintunDLL, wintunErr = windows.LoadDLL("wintun.dll")
		if wintunErr != nil {
			wintunErr = fmt.Errorf("failed to load wintun.dll: %w (download from https://www.wintun.net/)", wintunErr)
			return
		}

		wintunCreateAdapter, wintunErr = wintunDLL.FindProc("WintunCreateAdapter")
		if wintunErr != nil {
			return
		}
		wintunCloseAdapter, wintunErr = wintunDLL.FindProc("WintunCloseAdapter")
		if wintunErr != nil {
			return
		}
		wintunStartSession, wintunErr = wintunDLL.FindProc("WintunStartSession")
		if wintunErr != nil {
			return
		}
		wintunEndSession, wintunErr = wintunDLL.FindProc("WintunEndSession")
		if wintunErr != nil {
			return
		}
		wintunGetReadWaitEvent, wintunErr = wintunDLL.FindProc("WintunGetReadWaitEvent")
		if wintunErr != nil {
			return
		}
		wintunReceivePacket, wintunErr = wintunDLL.FindProc("WintunReceivePacket")
		if wintunErr != nil {
			return
		}
		wintunReleaseReceivePacket, wintunErr = wintunDLL.FindProc("WintunReleaseReceivePacket")
		if wintunErr != nil {
			return
		}
		wintunAllocateSendPacket, wintunErr = wintunDLL.FindProc("WintunAllocateSendPacket")
		if wintunErr != nil {
			return
		}
		wintunSendPacket, wintunErr = wintunDLL.FindProc("WintunSendPacket")
		if wintunErr != nil {
			return
		}
		wintunGetAdapterLUID, wintunErr = wintunDLL.FindProc("WintunGetAdapterLUID")
		if wintunErr != nil {
			return
		}
	})
	return wintunErr
}

// stringToUTF16Ptr converts a Go string to a Windows UTF16 pointer
func stringToUTF16Ptr(s string) *uint16 {
	ptr, _ := windows.UTF16PtrFromString(s)
	return ptr
}

// NewTAPDevice creates a new Wintun adapter
func NewTAPDevice(name string) (*TAPDevice, error) {
	if err := loadWintun(); err != nil {
		return nil, err
	}

	// Create adapter
	// WintunCreateAdapter(Name, TunnelType, RequestedGUID) -> Adapter
	namePtr := stringToUTF16Ptr(name)
	typePtr := stringToUTF16Ptr("LanParty")

	adapter, _, err := wintunCreateAdapter.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(typePtr)),
		0, // No specific GUID requested
	)
	if adapter == 0 {
		return nil, fmt.Errorf("WintunCreateAdapter failed: %v", err)
	}

	// Get adapter LUID for IP configuration
	var luid LUID
	wintunGetAdapterLUID.Call(adapter, uintptr(unsafe.Pointer(&luid)))

	// Start session
	session, _, err := wintunStartSession.Call(adapter, wintunRingCapacity)
	if session == 0 {
		wintunCloseAdapter.Call(adapter)
		return nil, fmt.Errorf("WintunStartSession failed: %v", err)
	}

	// Get read event for efficient waiting
	readEvent, _, _ := wintunGetReadWaitEvent.Call(session)

	return &TAPDevice{
		adapter:   adapter,
		session:   session,
		name:      name,
		luid:      luid,
		readEvent: windows.Handle(readEvent),
	}, nil
}

// Name returns the interface name
func (t *TAPDevice) Name() string {
	return t.name
}

// SetIPAddress configures the IP address using netsh
func (t *TAPDevice) SetIPAddress(ip net.IP, cidr *net.IPNet) error {
	t.ip = ip
	t.cidr = cidr

	// Use netsh to configure IP
	// netsh interface ip set address "LanParty" static <ip> <mask>
	mask := net.IP(cidr.Mask).String()
	ipStr := ip.String()

	if err := runCmd("netsh", "interface", "ip", "set", "address",
		t.name, "static", ipStr, mask); err != nil {
		return fmt.Errorf("failed to set IP address: %w", err)
	}

	return nil
}

// SetUp brings the interface up (Windows handles this automatically)
func (t *TAPDevice) SetUp() error {
	// Interface is automatically up when adapter is created
	return nil
}

// SetMTU sets the interface MTU
func (t *TAPDevice) SetMTU(mtu int) error {
	// Use netsh to set MTU
	if err := runCmd("netsh", "interface", "ipv4", "set", "subinterface",
		t.name, fmt.Sprintf("mtu=%d", mtu), "store=persistent"); err != nil {
		// MTU setting might fail on some Windows versions, not critical
		return nil
	}
	return nil
}

// Read reads an IP packet from the Wintun adapter
// Note: Wintun operates at Layer 3 (IP), not Layer 2 (Ethernet)
// We need to wrap/unwrap Ethernet headers for compatibility
func (t *TAPDevice) Read(buf []byte) (int, error) {
	// Wait for packet
	windows.WaitForSingleObject(t.readEvent, windows.INFINITE)

	var packetSize uint32
	packet, _, _ := wintunReceivePacket.Call(t.session, uintptr(unsafe.Pointer(&packetSize)))
	if packet == 0 {
		return 0, nil // No packet available
	}

	// Copy packet data
	if int(packetSize) > len(buf)-14 {
		packetSize = uint32(len(buf) - 14)
	}

	// Create fake Ethernet header for compatibility with our protocol
	// Dest MAC (6 bytes) + Src MAC (6 bytes) + EtherType (2 bytes)
	// We use broadcast MAC and IPv4 EtherType
	copy(buf[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) // Dest: broadcast
	copy(buf[6:12], []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00}) // Src: zeros
	buf[12] = 0x08 // EtherType: IPv4
	buf[13] = 0x00

	// Copy IP packet after Ethernet header
	srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(packet)), packetSize)
	copy(buf[14:], srcSlice)

	wintunReleaseReceivePacket.Call(t.session, packet)

	return int(packetSize) + 14, nil
}

// Write writes an IP packet to the Wintun adapter
// We strip the Ethernet header since Wintun is Layer 3
func (t *TAPDevice) Write(frame []byte) (int, error) {
	if len(frame) < 14 {
		return 0, nil // Invalid frame
	}

	// Skip Ethernet header (14 bytes)
	ipPacket := frame[14:]
	packetSize := len(ipPacket)

	if packetSize == 0 {
		return len(frame), nil
	}

	// Allocate send buffer
	packet, _, _ := wintunAllocateSendPacket.Call(t.session, uintptr(packetSize))
	if packet == 0 {
		return 0, fmt.Errorf("WintunAllocateSendPacket failed")
	}

	// Copy data
	dstSlice := unsafe.Slice((*byte)(unsafe.Pointer(packet)), packetSize)
	copy(dstSlice, ipPacket)

	// Send packet
	wintunSendPacket.Call(t.session, packet)

	return len(frame), nil
}

// Close closes the Wintun adapter
func (t *TAPDevice) Close() error {
	if t.session != 0 {
		wintunEndSession.Call(t.session)
		t.session = 0
	}
	if t.adapter != 0 {
		wintunCloseAdapter.Call(t.adapter)
		t.adapter = 0
	}
	return nil
}
