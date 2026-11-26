package caller

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"

	gopsnet "github.com/shirou/gopsutil/v4/net"
	gopsproc "github.com/shirou/gopsutil/v4/process"
)

const maxAncestorLevels = 15

// Process describes one process in the caller's ancestry chain.
type Process struct {
	PID  int32  `json:"pid"`
	Name string `json:"name"`
	Exe  string `json:"exe"`
}

// Info captures the resolved local caller behind a loopback TCP connection.
type Info struct {
	// Chain holds processes from outermost ancestor first to the peer process last.
	Chain   []Process `json:"chain,omitempty"`
	Label   string    `json:"label"`
	Unknown bool      `json:"unknown"`
	Blocked bool      `json:"blocked"`
}

// Unknown returns an Info representing an unresolved caller.
func Unknown() *Info {
	return &Info{
		Label:   "unknown",
		Unknown: true,
	}
}

type infoContextKey struct{}
type connCacheContextKey struct{}

type connCache struct {
	once sync.Once
	info *Info
}

// WithContext stores caller Info on ctx for downstream MCP handlers.
func WithContext(ctx context.Context, info *Info) context.Context {
	return context.WithValue(ctx, infoContextKey{}, info)
}

// FromContext retrieves caller Info from ctx, or nil if absent.
func FromContext(ctx context.Context) *Info {
	info, _ := ctx.Value(infoContextKey{}).(*Info)
	return info
}

// WithConnCache attaches a per-connection cache to ctx. Intended for http.Server.ConnContext
// so keep-alive requests on the same TCP connection reuse a single lookup.
func WithConnCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, connCacheContextKey{}, &connCache{})
}

// LookupCached resolves the caller for remoteAddr -> localPort, caching the result
// for the lifetime of the TCP connection when WithConnCache was used.
func LookupCached(ctx context.Context, remoteAddr string, localPort uint32) *Info {
	if cache, ok := ctx.Value(connCacheContextKey{}).(*connCache); ok && cache != nil {
		cache.once.Do(func() {
			cache.info = Lookup(ctx, remoteAddr, localPort)
		})
		return cache.info
	}
	return Lookup(ctx, remoteAddr, localPort)
}

// Lookup finds the local process owning the peer end of a loopback TCP connection
// and walks its ancestor chain. On lookup failure it returns Unknown().
func Lookup(ctx context.Context, remoteAddr string, localPort uint32) *Info {
	remoteIP, remotePort, ok := parseRemoteAddr(remoteAddr)
	if !ok {
		return Unknown()
	}

	conns, err := gopsnet.ConnectionsWithContext(ctx, "tcp")
	if err != nil {
		return Unknown()
	}

	selfPID := int32(os.Getpid())
	var peerPID int32
	for _, c := range conns {
		if c.Pid <= 0 || c.Pid == selfPID {
			continue
		}
		if c.Laddr.Port != remotePort || c.Raddr.Port != localPort {
			continue
		}
		if !ipsEqual(c.Laddr.IP, remoteIP) {
			continue
		}
		peerPID = c.Pid
		break
	}
	if peerPID <= 0 {
		return Unknown()
	}

	chain := walkAncestors(ctx, peerPID)
	if len(chain) == 0 {
		return Unknown()
	}
	return BuildInfo(chain)
}

// BuildInfo builds caller Info from an outermost-first process chain.
func BuildInfo(chain []Process) *Info {
	if len(chain) == 0 {
		return Unknown()
	}
	blocked := false
	labels := make([]string, 0, len(chain))
	for _, p := range chain {
		if isHerdrExecutable(p.Exe, p.Name) {
			blocked = true
		}
		labels = append(labels, displayName(p))
	}
	return &Info{
		Chain:   chain,
		Label:   strings.Join(labels, " → "),
		Unknown: false,
		Blocked: blocked,
	}
}

func walkAncestors(ctx context.Context, startPID int32) []Process {
	var rev []Process
	seen := make(map[int32]bool, maxAncestorLevels)
	pid := startPID

	for pid > 1 && len(rev) < maxAncestorLevels && !seen[pid] {
		seen[pid] = true
		proc, err := gopsproc.NewProcessWithContext(ctx, pid)
		if err != nil {
			break
		}
		name, _ := proc.NameWithContext(ctx)
		exe, _ := proc.ExeWithContext(ctx)
		rev = append(rev, Process{
			PID:  pid,
			Name: name,
			Exe:  exe,
		})

		ppid, err := proc.PpidWithContext(ctx)
		if err != nil || ppid <= 1 || ppid == pid {
			break
		}
		pid = ppid
	}

	// Reverse so outermost ancestor is first and peer process is last.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func isHerdrExecutable(exe, name string) bool {
	if exe != "" {
		if isHerdrName(baseName(exe)) {
			return true
		}
	}
	if name != "" {
		if isHerdrName(name) {
			return true
		}
	}
	return false
}

func isHerdrName(v string) bool {
	c := strings.ToLower(strings.TrimSpace(v))
	c = strings.TrimSuffix(c, ".exe")
	return c == "herdr" || c == "herdr-core"
}

func displayName(p Process) string {
	if app := macOSAppBundleName(p.Exe); app != "" {
		return app
	}
	if s := strings.TrimSpace(p.Name); s != "" {
		return s
	}
	if p.Exe != "" {
		return baseName(p.Exe)
	}
	return fmt.Sprintf("pid:%d", p.PID)
}

// macOSAppBundleName extracts "<Name>.app" when exe is the main bundle binary
// under "<Name>.app/Contents/MacOS/<bin>".
func macOSAppBundleName(exe string) string {
	if exe == "" {
		return ""
	}
	const marker = ".app/Contents/MacOS/"
	idx := strings.LastIndex(exe, marker)
	if idx < 0 {
		return ""
	}
	prefix := exe[:idx+len(".app")]
	return baseName(prefix)
}

func baseName(p string) string {
	p = strings.TrimRight(p, `/\`)
	if p == "" {
		return ""
	}
	i := strings.LastIndexAny(p, `/\`)
	if i >= 0 {
		return p[i+1:]
	}
	return p
}

func parseRemoteAddr(addr string) (netip.Addr, uint32, bool) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	ip = ip.Unmap()
	var port uint32
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port == 0 {
		return netip.Addr{}, 0, false
	}
	return ip, port, true
}

func ipsEqual(raw string, target netip.Addr) bool {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return ip.Unmap() == target
}
