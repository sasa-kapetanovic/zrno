package pocketnet

// Device discovery without root: the dashboard runs as an unprivileged user,
// so instead of raw ARP packets we send one tiny UDP datagram to every
// address on the subnet. To deliver it the kernel has to ARP for the
// address; whoever answers lands in the kernel's neighbour table, which we
// then read over netlink (with its reachability state, unlike /proc/net/arp).

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// maxPrefix: never sweep more than a /24 (254 hosts), even on bigger LANs.
const maxPrefix = 24

// subnet returns the interface's own IPv4 address and the network to sweep:
// the interface's on-link network, narrowed to the /24 around it if larger.
func subnet(iface string) (*net.Interface, net.IP, *net.IPNet, error) {
	ifc, err := net.InterfaceByName(iface)
	if err != nil {
		return nil, nil, nil, err
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil, nil, nil, err
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.To4() == nil {
			continue
		}
		self := ipn.IP.To4()
		ones, _ := ipn.Mask.Size()
		if ones < maxPrefix {
			ones = maxPrefix
		}
		mask := net.CIDRMask(ones, 32)
		return ifc, self, &net.IPNet{IP: self.Mask(mask), Mask: mask}, nil
	}
	return nil, nil, nil, fmt.Errorf("%s has no IPv4 address (offline?)", iface)
}

// hosts lists the usable addresses of n, without network/broadcast and self.
func hosts(n *net.IPNet, self net.IP) []net.IP {
	ones, bits := n.Mask.Size()
	if bits != 32 || ones > 30 {
		return nil
	}
	base := binary.BigEndian.Uint32(n.IP.To4())
	size := uint32(1) << (32 - ones)
	out := make([]net.IP, 0, size-2)
	for i := uint32(1); i < size-1; i++ {
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, base+i)
		if !ip.Equal(self) {
			out = append(out, ip)
		}
	}
	return out
}

// sweep pokes every host with a 1-byte UDP datagram to the discard port,
// which makes the kernel resolve it via ARP. Paced to stay gentle.
func sweep(ctx context.Context, targets []net.IP, progress func(done int)) {
	for i, ip := range targets {
		if ctx.Err() != nil {
			return
		}
		if c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: 9}); err == nil {
			_, _ = c.Write([]byte{0})
			_ = c.Close()
		}
		progress(i + 1)
		time.Sleep(3 * time.Millisecond)
	}
}

// neighbour states (linux/neighbour.h)
const (
	nudIncomplete = 0x01
	nudReachable  = 0x02
	nudStale      = 0x04
	nudDelay      = 0x08
	nudProbe      = 0x10
	nudFailed     = 0x20
	nudNoARP      = 0x40
	nudPermanent  = 0x80
)

type neighbour struct {
	IP    net.IP
	MAC   net.HardwareAddr
	State uint16
}

func (n neighbour) online() bool { return n.State&(nudReachable|nudPermanent|nudNoARP) != 0 }
func (n neighbour) pending() bool {
	return n.State&(nudIncomplete|nudDelay|nudProbe) != 0
}

// neighbours dumps the kernel's IPv4 neighbour table for one interface.
func neighbours(ifindex int) ([]neighbour, error) {
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETNEIGH, syscall.AF_INET)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil, err
	}
	var out []neighbour
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWNEIGH {
			continue
		}
		n, idx, ok := parseNdMsg(m.Data)
		if ok && idx == ifindex && n.IP != nil {
			out = append(out, n)
		}
	}
	return out, nil
}

// parseNdMsg decodes struct ndmsg (12 bytes) followed by rtattrs.
func parseNdMsg(b []byte) (n neighbour, ifindex int, ok bool) {
	const ndmsgLen = 12
	if len(b) < ndmsgLen {
		return n, 0, false
	}
	ifindex = int(int32(nativeEndian.Uint32(b[4:8])))
	n.State = nativeEndian.Uint16(b[8:10])
	b = b[ndmsgLen:]
	for len(b) >= 4 {
		l := int(nativeEndian.Uint16(b[0:2]))
		typ := nativeEndian.Uint16(b[2:4])
		if l < 4 || l > len(b) {
			break
		}
		val := b[4:l]
		switch typ {
		case 1: // NDA_DST
			if len(val) == 4 {
				n.IP = net.IP(append([]byte(nil), val...))
			}
		case 2: // NDA_LLADDR
			if len(val) == 6 {
				n.MAC = net.HardwareAddr(append([]byte(nil), val...))
			}
		}
		b = b[(l+3)&^3:] // attributes are 4-byte aligned
	}
	return n, ifindex, true
}

var nativeEndian binary.ByteOrder = func() binary.ByteOrder {
	x := uint16(1)
	if *(*byte)(unsafe.Pointer(&x)) == 1 {
		return binary.LittleEndian
	}
	return binary.BigEndian
}()

// waitNeighbours polls the table until every address of the sweep has
// settled (answered or given up), or the deadline passes.
func waitNeighbours(ctx context.Context, ifindex int, n *net.IPNet, maxWait time.Duration) ([]neighbour, error) {
	deadline := time.Now().Add(maxWait)
	time.Sleep(1500 * time.Millisecond) // first ARP round trip
	for {
		all, err := neighbours(ifindex)
		if err != nil {
			return nil, err
		}
		var mine []neighbour
		busy := false
		for _, x := range all {
			if n.Contains(x.IP) {
				mine = append(mine, x)
				busy = busy || x.pending()
			}
		}
		if !busy || time.Now().After(deadline) || ctx.Err() != nil {
			return mine, ctx.Err()
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// defaultGateway reads the default route of iface from /proc/net/route.
func defaultGateway(iface string) net.IP {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 3 || fl[0] != iface || fl[1] != "00000000" {
			continue
		}
		var gw uint32
		if _, err := fmt.Sscanf(fl[2], "%08X", &gw); err == nil && gw != 0 {
			ip := make(net.IP, 4)
			nativeEndian.PutUint32(ip, gw) // kernel prints the raw value in host byte order
			return ip
		}
	}
	return nil
}

// leases reads hostnames handed out by NetworkManager's dnsmasq when the Pi
// runs its own access point: "expiry mac ip hostname clientid".
func leases(iface string) map[string]string {
	out := map[string]string{}
	f, err := os.Open("/var/lib/NetworkManager/dnsmasq-" + iface + ".leases")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) >= 4 && fl[3] != "*" {
			out[strings.ToLower(fl[1])] = fl[3]
		}
	}
	return out
}

var errBusy = errors.New("a scan is already running")
