package store

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// ParseSMBPath separates the share to mount from the directory in that share.
// A percent sign is literal in UNC paths and an escape in smb:// URLs.
func ParseSMBPath(raw string) (share, folder string, err error) {
	address := strings.TrimSpace(raw)
	if len(address) >= 2 && address[0] == '"' && address[len(address)-1] == '"' {
		address = address[1 : len(address)-1]
	}
	address = strings.ReplaceAll(address, `\`, "/")
	isURL := strings.HasPrefix(strings.ToLower(address), "smb://")
	if isURL {
		address = address[len("smb:"):]
	} else if strings.HasPrefix(strings.ToLower(address), "//?/unc/") {
		address = address[len("//?/unc/"):]
	}
	invalid := errors.New(`enter an SMB path such as \\server\share\folder or smb://server/share/folder`)
	parts := strings.Split(strings.TrimRight(strings.TrimPrefix(address, "//"), "/"), "/")
	server := parts[0]
	host, port, hasPort := strings.Cut(server, ":")
	if len(parts) < 2 || host == "" || strings.ContainsAny(host, `@?#%<>"|`) || strings.IndexFunc(host, unicode.IsSpace) >= 0 || strings.IndexFunc(host, unicode.IsControl) >= 0 {
		return "", "", invalid
	}
	if hasPort {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", "", errors.New("SMB port must be between 1 and 65535")
		}
	}
	for i, part := range parts[1:] {
		if isURL {
			if strings.ContainsAny(part, "?#") {
				return "", "", invalid
			}
			decoded, err := url.PathUnescape(part)
			if err != nil {
				return "", "", invalid
			}
			part = decoded
		}
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\<>:"|?*`) || strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return "", "", invalid
		}
		parts[i+1] = part
	}
	folder = strings.Join(parts[2:], "/")
	if folder != "" && !validKey(folder) {
		return "", "", invalid
	}
	return "//" + server + "/" + parts[1], folder, nil
}

func (c SMBConfig) Address() string {
	share, folder, err := ParseSMBPath(c.Share)
	if err != nil {
		return "SMB share"
	}
	server, shareName, _ := strings.Cut(strings.TrimPrefix(share, "//"), "/")
	if c.Port != 0 && c.Port != 445 && !strings.Contains(server, ":") {
		share = fmt.Sprintf("//%s:%d/%s", server, c.Port, shareName)
	}
	if folder != "" {
		share += "/" + folder
	}
	return share
}

// Normalize keeps a single share address and an optional folder, and accepts
// both a plain account name and the Windows DOMAIN\username form.
func (c SMBConfig) Normalize() (SMBConfig, string, error) {
	share, folder, err := ParseSMBPath(c.Share)
	if err != nil {
		return c, "", err
	}
	c.Share = share
	server, shareName, _ := strings.Cut(strings.TrimPrefix(c.Share, "//"), "/")
	if host, port, hasPort := strings.Cut(server, ":"); hasPort {
		addressPort, _ := strconv.Atoi(port) // ParseSMBPath already validated the port.
		if c.Port != 0 && c.Port != addressPort {
			return c, "", errors.New("the port in the SMB address does not match the repository port")
		}
		c.Share, c.Port = "//"+host+"/"+shareName, addressPort
	}
	c.Username, c.Domain = strings.TrimSpace(c.Username), strings.TrimSpace(c.Domain)
	if domain, name, qualified := strings.Cut(c.Username, `\`); qualified {
		domain, name = strings.TrimSpace(domain), strings.TrimSpace(name)
		if domain == "" || name == "" || strings.Contains(name, `\`) {
			return c, "", errors.New(`enter an SMB username or DOMAIN\username`)
		}
		if c.Domain != "" && !strings.EqualFold(c.Domain, domain) {
			return c, "", errors.New("the domain in the username does not match the Domain field")
		}
		if domain == "." {
			domain = "" // Let the server choose its local account domain.
		}
		c.Domain, c.Username = domain, name
	}
	if c.Username == "" || c.Password == "" {
		return c, "", errors.New("enter the SMB username and password")
	}
	if strings.IndexFunc(c.Username+c.Domain, unicode.IsControl) >= 0 || strings.Contains(c.Domain, `\`) {
		return c, "", errors.New("invalid SMB username or domain")
	}
	if c.Port < 0 || c.Port > 65535 {
		return c, "", errors.New("SMB port must be between 1 and 65535")
	}
	return c, folder, nil
}
