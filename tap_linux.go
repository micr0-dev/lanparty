//go:build linux

package lanparty

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"unsafe"
)

const (
	tunDevice  = "/dev/net/tun"
	ifnameSize = 16
)

// ioctl constants
const (
	tunSetIFF   = 0x400454ca
	iffTAP      = 0x0002
	iffNoPi     = 0x1000
	iffMultiQueue = 0x0100
)

// ifreq structure for ioctl
type ifreq struct {
	name  [ifnameSize]byte
	flags uint16
	_     [22]byte // padding
}

// TAPDevice represents a TAP network interface
type TAPDevice struct {
	file   *os.File
	name   string
	ip     net.IP
	cidr   *net.IPNet
}

// NewTAPDevice creates a new TAP device with the given name
func NewTAPDevice(name string) (*TAPDevice, error) {
	// Open the tun device
	fd, err := syscall.Open(tunDevice, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w (are you root?)", tunDevice, err)
	}

	// Set up the ifreq struct
	var req ifreq
	copy(req.name[:], name)
	req.flags = iffTAP | iffNoPi

	// Call ioctl to create the device
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tunSetIFF, uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("ioctl TUNSETIFF failed: %v", errno)
	}

	// Extract the actual interface name (kernel may have modified it)
	actualName := string(req.name[:])
	for i, b := range req.name {
		if b == 0 {
			actualName = string(req.name[:i])
			break
		}
	}

	return &TAPDevice{
		file: os.NewFile(uintptr(fd), tunDevice),
		name: actualName,
	}, nil
}

// Name returns the interface name
func (t *TAPDevice) Name() string {
	return t.name
}

// SetIPAddress configures the IP address on the TAP interface using netlink-style ioctls
func (t *TAPDevice) SetIPAddress(ip net.IP, cidr *net.IPNet) error {
	t.ip = ip
	t.cidr = cidr

	// Use 'ip' command for simplicity and reliability
	// This avoids complex netlink programming
	ipStr := fmt.Sprintf("%s/%d", ip.String(), maskSize(cidr.Mask))

	// Run: ip addr add <ip>/<mask> dev <iface>
	if err := runCmd("ip", "addr", "add", ipStr, "dev", t.name); err != nil {
		return fmt.Errorf("failed to set IP address: %w", err)
	}

	return nil
}

// SetUp brings the interface up
func (t *TAPDevice) SetUp() error {
	if err := runCmd("ip", "link", "set", t.name, "up"); err != nil {
		return fmt.Errorf("failed to bring interface up: %w", err)
	}
	return nil
}

// SetMTU sets the interface MTU
func (t *TAPDevice) SetMTU(mtu int) error {
	if err := runCmd("ip", "link", "set", t.name, "mtu", fmt.Sprintf("%d", mtu)); err != nil {
		return fmt.Errorf("failed to set MTU: %w", err)
	}
	return nil
}

// Read reads an Ethernet frame from the TAP device
func (t *TAPDevice) Read(buf []byte) (int, error) {
	return t.file.Read(buf)
}

// Write writes an Ethernet frame to the TAP device
func (t *TAPDevice) Write(frame []byte) (int, error) {
	return t.file.Write(frame)
}

// Close closes the TAP device
func (t *TAPDevice) Close() error {
	return t.file.Close()
}

// maskSize returns the number of bits in a subnet mask
func maskSize(mask net.IPMask) int {
	ones, _ := mask.Size()
	return ones
}

// runCmd is a helper to run shell commands
func runCmd(name string, args ...string) error {
	cmd := newCommand(name, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %s", err, string(output))
	}
	return nil
}
