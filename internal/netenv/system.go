package netenv

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// systemProxy reads the OS proxy settings. Linux has no system-wide store
// beyond the environment variables, which are read separately.
func systemProxy(ctx context.Context) SystemProxy {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
		if err != nil {
			return SystemProxy{unread: true}
		}
		return parseScutil(string(out))
	case "windows":
		reg := filepath.Join(os.Getenv("SystemRoot"), "System32", "reg.exe")
		out, err := exec.CommandContext(ctx, reg, "query", // #nosec G204 G702 -- fixed system binary and key; SystemRoot is set by Windows
			`HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`).Output()
		if err != nil {
			return SystemProxy{unread: true}
		}
		return parseWindowsRegistry(string(out))
	}
	return SystemProxy{}
}

// parseScutil reads `scutil --proxy` output.
func parseScutil(out string) (p SystemProxy) {
	values := map[string]string{}
	// Only the outer dictionary holds the settings in force. Nested ones
	// (__SCOPED__) describe single interfaces.
	depth, inExceptions := 0, false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		key, val, ok := strings.Cut(line, " : ")
		switch {
		case line == "}":
			depth--
			inExceptions = false
		case strings.HasSuffix(line, "{"):
			inExceptions = depth == 1 && strings.HasPrefix(key, "ExceptionsList")
			depth++
		case !ok:
		case inExceptions:
			p.Exceptions = append(p.Exceptions, val)
		case depth == 1:
			values[key] = val
		}
	}
	endpoint := func(kind, scheme string) string {
		host := values[kind+"Proxy"]
		if values[kind+"Enable"] != "1" || host == "" {
			return ""
		}
		port, err := strconv.Atoi(values[kind+"Port"])
		if err != nil {
			return ""
		}
		return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port))
	}
	socks := endpoint("SOCKS", "socks5")
	p.HTTP = parseProxy(endpoint("HTTP", "http"), socks)
	p.HTTPS = parseProxy(endpoint("HTTPS", "http"), socks)
	p.ExcludeSimple = values["ExcludeSimpleHostnames"] == "1"
	if values["ProxyAutoConfigEnable"] == "1" {
		p.PACURL = values["ProxyAutoConfigURLString"]
	}
	return p
}

// parseWindowsRegistry reads `reg query` output of the Internet Settings key.
func parseWindowsRegistry(out string) (p SystemProxy) {
	values := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.HasPrefix(f[1], "REG_") {
			values[f[0]] = strings.Join(f[2:], " ")
		}
	}
	p.PACURL = values["AutoConfigURL"]
	if values["ProxyEnable"] != "0x1" {
		return p
	}
	// ProxyServer is "host:port" for all protocols, or "http=h:p;https=h:p".
	server := values["ProxyServer"]
	if !strings.Contains(server, "=") {
		p.HTTP = parseProxy(server)
		p.HTTPS = p.HTTP
	} else {
		for _, part := range strings.Split(server, ";") {
			kind, addr, _ := strings.Cut(part, "=")
			switch strings.ToLower(strings.TrimSpace(kind)) {
			case "http":
				p.HTTP = parseProxy(addr)
			case "https":
				p.HTTPS = parseProxy(addr)
			}
		}
	}
	for _, e := range strings.Split(values["ProxyOverride"], ";") {
		if e = strings.TrimSpace(e); e != "" {
			p.Exceptions = append(p.Exceptions, e)
		}
	}
	return p
}
