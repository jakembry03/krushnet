package neighbors

import (
	"encoding/binary"
	"net"
	"net/netip"
	"syscall"
)

// New returns a reader for the Linux neighbor table.
func New() *Table { return &Table{} }

const (
	ndmsgLen   = 12          // struct ndmsg
	ndaDst     = 1           // NDA_DST
	ndaLLAddr  = 2           // NDA_LLADDR
	nudInvalid = 0x01 | 0x20 // NUD_INCOMPLETE | NUD_FAILED
)

// Entries returns every resolved neighbor as address → MAC (lowercase, colon-separated).
func (t *Table) Entries() (map[string]string, error) {
	raw, err := syscall.NetlinkRIB(syscall.RTM_GETNEIGH, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(raw)
	if err != nil {
		return nil, err
	}
	return parseNeigh(msgs), nil
}

func parseNeigh(msgs []syscall.NetlinkMessage) map[string]string {
	out := map[string]string{}
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWNEIGH || len(m.Data) < ndmsgLen {
			continue
		}
		state := binary.NativeEndian.Uint16(m.Data[8:10])
		if state&nudInvalid != 0 {
			continue
		}
		var dst netip.Addr
		var mac net.HardwareAddr
		b := m.Data[ndmsgLen:]
		for len(b) >= 4 {
			l := int(binary.NativeEndian.Uint16(b[0:2]))
			typ := binary.NativeEndian.Uint16(b[2:4]) & 0x3fff
			if l < 4 || l > len(b) {
				break
			}
			val := b[4:l]
			switch typ {
			case ndaDst:
				dst, _ = netip.AddrFromSlice(val)
			case ndaLLAddr:
				mac = net.HardwareAddr(append([]byte(nil), val...))
			}
			adv := (l + 3) &^ 3
			if adv > len(b) {
				break
			}
			b = b[adv:]
		}
		if !dst.IsValid() || dst.IsMulticast() || len(mac) != 6 || isZero(mac) {
			continue
		}
		out[Key(dst)] = mac.String()
	}
	return out
}

func isZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
