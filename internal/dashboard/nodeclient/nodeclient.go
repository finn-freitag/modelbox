// Package nodeclient sends inference requests from the dashboard to node
// agents over HTTP/2 with mutual TLS (ARCHITECTURE.md §1).
//
// The node is identified by UUID (pki.NodeClientTLS checks CA + node
// identity, not host names). Revocation is enforced twice: during the TLS
// handshake (the presented serial must be the node's current one in the
// database) and on every request (the serial of the connection that carried
// the response is re-checked against the deployment's freshly loaded node row
// before any byte is forwarded to the client). Transports are cached per node
// and dropped when the node's certificate or address changes.
//
// Request format (node proxy contract, internal/node/proxy.go):
// POST {advertise_url}/d/{driver}/{upstream path} with header
// X-Modelbox-Deployment: <deployment id>.
package nodeclient

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/pki"
)

// DeploymentHeader carries the deployment id to the node.
const DeploymentHeader = "X-Modelbox-Deployment"

// ErrRevoked is returned when the node's certificate is not (or no longer)
// accepted.
var ErrRevoked = errors.New("node certificate revoked")

// SerialChecker reports whether serial is currently accepted for node id.
type SerialChecker func(ctx context.Context, nodeID, serial string) bool

// Client talks to nodes.
type Client struct {
	caCert  *x509.Certificate
	cert    *pki.CertStore
	checker SerialChecker

	mu    sync.Mutex
	nodes map[string]*entry
}

type entry struct {
	url string
	rt  *http.Transport
}

// New returns a client presenting cert (CN=dashboard).
func New(caCert *x509.Certificate, cert *pki.CertStore, checker SerialChecker) *Client {
	return &Client{caCert: caCert, cert: cert, checker: checker, nodes: map[string]*entry{}}
}

// Invalidate drops the cached transport of a node (cert/address change,
// revocation).
func (c *Client) Invalidate(nodeID string) {
	c.mu.Lock()
	e := c.nodes[nodeID]
	delete(c.nodes, nodeID)
	c.mu.Unlock()
	if e != nil {
		e.rt.CloseIdleConnections()
	}
}

func (c *Client) transport(n *store.Node) *http.Transport {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.nodes[n.ID]; e != nil && e.url == n.AdvertiseURL {
		return e.rt
	} else if e != nil {
		e.rt.CloseIdleConnections()
	}
	nodeID := n.ID
	tlsCfg := pki.NodeClientTLS(c.caCert, c.cert, nodeID, func(leaf *x509.Certificate) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !c.checker(ctx, nodeID, pki.SerialString(leaf.SerialNumber)) {
			return ErrRevoked
		}
		return nil
	})
	rt := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   10 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: time.Second,
	}
	c.nodes[n.ID] = &entry{url: n.AdvertiseURL, rt: rt}
	return rt
}

// Request is one proxied inference call.
type Request struct {
	Node         *store.Node
	DeploymentID string
	Driver       string
	Path         string // upstream path, e.g. "/api/chat"
	Body         io.Reader
	ContentType  string
}

// Do sends the request. The caller must close the response body. Non-2xx
// responses are returned as-is (callers map node errors).
func (c *Client) Do(ctx context.Context, r Request) (*http.Response, error) {
	n := r.Node
	if n == nil || n.Revoked() {
		return nil, ErrRevoked
	}
	base := strings.TrimRight(n.AdvertiseURL, "/")
	if !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("node %s has no https advertise_url", n.ID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/d/"+r.Driver+r.Path, r.Body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(DeploymentHeader, r.DeploymentID)
	if r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	resp, err := c.transport(n).RoundTrip(req)
	if err != nil {
		if errors.Is(err, ErrRevoked) {
			return nil, ErrRevoked
		}
		return nil, err
	}
	// Per-request revocation check on the connection that served us.
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 ||
		!n.SerialAccepted(pki.SerialString(resp.TLS.PeerCertificates[0].SerialNumber), time.Now(), revocationGrace) {
		resp.Body.Close()
		c.Invalidate(n.ID)
		return nil, ErrRevoked
	}
	return resp, nil
}

// revocationGrace mirrors core.RenewalGrace (kept local to avoid an import
// cycle; both are 10 minutes).
const revocationGrace = 10 * time.Minute
