package config

import "strings"

// Connection is the DUBI connection given on the command line or in the
// environment: --dubi-endpoint/DUBI_ENDPOINT, --dubi-token/DUBI_TOKEN and
// --dubi-ca/DUBI_CA (a PEM or a file path).
type Connection struct {
	Endpoints []string
	Token     string
	CA        []byte
	CAErr     error // an unreadable DUBI_CA file
}

// ParseConnection reads the connection from args and the environment.
func ParseConnection(args []string, getenv func(string) string, readFile func(string) ([]byte, error)) Connection {
	value := func(flag, env string) string {
		if v, ok := Flag(args, flag); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(getenv(env))
	}
	c := Connection{
		Endpoints: SplitList([]string{value("dubi-endpoint", "DUBI_ENDPOINT")}),
		Token:     value("dubi-token", "DUBI_TOKEN"),
	}
	if ca := value("dubi-ca", "DUBI_CA"); ca != "" {
		if strings.HasPrefix(ca, "-----BEGIN") {
			c.CA = []byte(ca)
		} else if data, err := readFile(ca); err != nil {
			c.CAErr = err
		} else {
			c.CA = data
		}
	}
	return c
}

// Identity is the identity given on the command line or in the environment:
// --project/DUBI_PROJECT, --profile/DUBI_PROFILE and --node/DUBI_NODE.
type Identity struct {
	Project, Profile, Node string
}

// ParseIdentity reads the identity from args and the environment.
func ParseIdentity(args []string, getenv func(string) string) Identity {
	value := func(name string) string {
		if value, ok := Flag(args, name); ok {
			return strings.TrimSpace(value)
		}
		return strings.TrimSpace(getenv("DUBI_" + strings.ToUpper(name)))
	}
	return Identity{Project: value("project"), Profile: value("profile"), Node: value("node")}
}

// Flag returns the last --name value or --name=value in args, stopping at
// "--".
func Flag(args []string, name string) (string, bool) {
	prefix := "--" + name
	value, found := "", false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == prefix && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			value, found = args[i+1], true
			i++
		}
		if strings.HasPrefix(arg, prefix+"=") {
			value, found = strings.TrimPrefix(arg, prefix+"="), true
		}
	}
	return value, found
}

// SplitList trims values and splits comma-separated items, dropping empty ones.
func SplitList(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		for _, endpoint := range strings.Split(value, ",") {
			if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
				result = append(result, endpoint)
			}
		}
	}
	return result
}
