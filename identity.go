package dubi

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dubi-project/dubi-go/internal/config"
)

// DefaultProject is the Project of a process that names none.
const DefaultProject = "default"

// Identity describes the process. Only the Token must be given; the rest
// has a default or is learned on connect.
type Identity struct {
	// Tenant is the Tenant bound to the DUBI Token, set once connected. It is
	// never configured.
	Tenant string
	// Project names the process's default Logbase and Cachebase and is the
	// default BUS group. --project, DUBI_PROJECT or dubi.project; "default".
	Project string
	// Profile selects which registrations load. Empty loads all.
	Profile string
	// Node identifies this process among the Project's processes, in log
	// records and traces: the Profile and a random suffix, such as
	// "web-k3x9q2" ("node-k3x9q2" without a Profile). --node or DUBI_NODE
	// names it instead, for a name that survives restarts.
	Node string
}

func WithProject(project string) Option {
	return func(rt *process) { rt.identity.Project = strings.TrimSpace(project) }
}

func WithProfile(profile string) Option {
	return func(rt *process) { rt.setProfile(profile) }
}

// setProfile sets the Profile from code, the default for --profile and
// DUBI_PROFILE.
func (rt *process) setProfile(profile string) {
	if !rt.profileFixed {
		rt.identity.Profile, rt.profileSet = strings.TrimSpace(profile), true
	}
}

func WithNode(node string) Option {
	return func(rt *process) {
		rt.identity.Node = strings.TrimSpace(node)
		rt.nodeSet = rt.identity.Node != ""
	}
}

var processIdentity struct {
	sync.Once
	value Identity
}

var processNode struct {
	sync.Once
	value string
}

var processRequest struct {
	sync.Once
	value string
}

var requestSequence atomic.Uint64

// newRequestID returns a leased cluster ID when the process is connected and
// one is at hand. Otherwise it uses one random process prefix and an atomic
// sequence, which never waits.
func newRequestID() string {
	if id, ok := leasedID(); ok {
		return id
	}
	processRequest.Do(func() { processRequest.value = newUniqueID("req") })
	var buffer [64]byte
	value := buffer[:0]
	value = append(value, processRequest.value...)
	value = append(value, '-')
	value = strconv.AppendUint(value, requestSequence.Add(1), 36)
	return string(value)
}

// newWriteScope is a short random scope for a Context copy sharing a request ID.
func newWriteScope() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		panic("dubi: cannot generate write scope: " + err.Error())
	}
	return hex.EncodeToString(buf)
}

// defaultNodeID is the Profile and a suffix drawn once per process.
func defaultNodeID(profile string) string {
	processNode.Do(func() {
		processNode.value = randomBase36(6)
	})
	if profile == "" {
		profile = "node"
	}
	return profile + "-" + processNode.value
}

func randomBase36(n int) string {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic("dubi: cannot generate random name: " + err.Error())
	}
	for i, b := range buf {
		buf[i] = digits[int(b)%len(digits)]
	}
	return string(buf)
}

func defaultIdentity() Identity {
	processIdentity.Do(func() {
		processIdentity.value = parseIdentity(os.Args[1:], os.Getenv)
	})
	return processIdentity.value
}

func parseIdentity(args []string, getenv func(string) string) Identity {
	id := config.ParseIdentity(args, getenv)
	return Identity{Project: id.Project, Profile: id.Profile, Node: id.Node}
}

func newUniqueID(prefix string) string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic("dubi: cannot generate unique ID: " + err.Error())
	}
	return prefix + "-" + hex.EncodeToString(buf)
}
