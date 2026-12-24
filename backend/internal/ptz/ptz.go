// Package ptz talks to an AW-UE150 (or mock-ue150) over its HTTP CGI interface, ported from
// mock-controller. One PanasonicClient is bound to a single camera's host:port.
package ptz

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"shotqueue-backend/internal/ptz/auth"
)

// Must match mock-ue150's ranges (tilt intentionally reuses the pan range there, so it does here
// too).
const (
	panMin  = 0x2d09
	panMax  = 0xd2f5
	tiltMin = panMin
	tiltMax = panMax
	zoomMin = 0x555
	zoomMax = 0xfff

	focusMin = 0x555
	focusMax = 0xfff
)

type Position struct {
	Pan  int `json:"pan"`
	Tilt int `json:"tilt"`
	Zoom int `json:"zoom"`
}

type PanasonicClient struct {
	Host    string
	Port    string
	client  *http.Client
	session *auth.Session
}

// username/password may both be empty for a camera with auth turned off; auth.RequestWithAuth
// only sends credentials once the camera actually challenges for them.
func NewPanasonic(host, port, username, password string) *PanasonicClient {
	return &PanasonicClient{
		Host:    host,
		Port:    port,
		client:  &http.Client{Timeout: 5 * time.Second},
		session: auth.NewSession(username, password),
	}
}

func reportAuth(event auth.Event) {
	// intentionally silent by default; callers can add logging by wrapping Client if needed
	_ = event
}

func (c *PanasonicClient) authedGet(url, uri string) (*http.Response, error) {
	return auth.RequestWithAuth(func(headers map[string]string) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			resp.Body.Close()
			return nil, &auth.StatusError{StatusCode: resp.StatusCode, Header: resp.Header}
		}
		return resp, nil
	}, c.session, http.MethodGet, uri, reportAuth)
}

func toHex(value int, width int) string {
	return strings.ToUpper(fmt.Sprintf("%0*x", width, value))
}

func clamp(value, min, max int) int {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func (c *PanasonicClient) camGet(cmd string) (string, error) {
	return c.cgiGet(fmt.Sprintf("/cgi-bin/aw_ptz?cmd=%%23%s&res=1", cmd))
}

// awCamGet sends a command on the aw_cam endpoint, which (unlike aw_ptz) takes no '#' prefix.
func (c *PanasonicClient) awCamGet(cmd string) (string, error) {
	return c.cgiGet(fmt.Sprintf("/cgi-bin/aw_cam?cmd=%s&res=1", cmd))
}

func (c *PanasonicClient) cgiGet(uri string) (string, error) {
	url := fmt.Sprintf("http://%s:%s%s", c.Host, c.Port, uri)
	resp, err := c.authedGet(url, uri)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	// aw_ptz errors start "eR", aw_cam errors "ER"
	if strings.HasPrefix(string(body), "eR") || strings.HasPrefix(string(body), "ER") {
		return "", fmt.Errorf("camera error: %s", body)
	}
	return string(body), nil
}

func (c *PanasonicClient) GetPosition() (Position, error) {
	body, err := c.camGet("PTV")
	if err != nil {
		return Position{}, err
	}
	if len(body) < 14 {
		return Position{}, fmt.Errorf("unexpected response: %s", body)
	}
	pan, err := strconv.ParseInt(body[3:7], 16, 32)
	if err != nil {
		return Position{}, err
	}
	tilt, err := strconv.ParseInt(body[7:11], 16, 32)
	if err != nil {
		return Position{}, err
	}
	zoom, err := strconv.ParseInt(body[11:14], 16, 32)
	if err != nil {
		return Position{}, err
	}
	return Position{Pan: int(pan), Tilt: int(tilt), Zoom: int(zoom)}, nil
}

// SetPositionRaw sends an exact pan/tilt/zoom (as returned by GetPosition) rather than converting
// from a percentage, so restoring a captured preset doesn't lose precision through pct round-trips.
func (c *PanasonicClient) SetPositionRaw(pos Position) error {
	if _, err := c.camGet(fmt.Sprintf("APC%s%s", toHex(pos.Pan, 4), toHex(pos.Tilt, 4))); err != nil {
		return err
	}
	if _, err := c.camGet(fmt.Sprintf("AXZ%s", toHex(pos.Zoom, 3))); err != nil {
		return err
	}
	return nil
}

// GetFocus reads the lens focus position (focusMin near .. focusMax far) from #PTV's focus field.
func (c *PanasonicClient) GetFocus() (int, error) {
	body, err := c.camGet("PTV")
	if err != nil {
		return 0, err
	}
	if len(body) < 17 {
		return 0, fmt.Errorf("unexpected response: %s", body)
	}
	focus, err := strconv.ParseInt(body[14:17], 16, 32)
	if err != nil {
		return 0, err
	}
	return int(focus), nil
}

// SetFocus moves the lens to an exact focus position. Only takes effect in Manual focus mode.
func (c *PanasonicClient) SetFocus(focus int) error {
	_, err := c.camGet(fmt.Sprintf("AXF%s", toHex(clamp(focus, focusMin, focusMax), 3)))
	return err
}

// OneTouchFocus runs a single auto-focus pass (Push Auto Focus). Only works in Manual focus mode.
func (c *PanasonicClient) OneTouchFocus() error {
	_, err := c.awCamGet("OSE:69:1")
	return err
}

// TouchFocus runs a single auto-focus pass at point (Touch AF). Only works in Manual focus mode
// with UHD Crop off.
func (c *PanasonicClient) TouchFocus(point FocusPoint) error {
	_, err := c.awCamGet(fmt.Sprintf("OSJ:28:%s:%s", toHex(clamp(point.X, 0, 100), 2), toHex(clamp(point.Y, 0, 100), 2)))
	return err
}

// IsAutoFocus reports whether the camera is in continuous auto focus mode (as opposed to Manual).
func (c *PanasonicClient) IsAutoFocus() (bool, error) {
	body, err := c.camGet("D1")
	if err != nil {
		return false, err
	}
	if len(body) < 3 || !strings.HasPrefix(body, "d1") {
		return false, fmt.Errorf("unexpected response: %s", body)
	}
	return body[2] == '1', nil
}

// SetAutoFocus switches between continuous auto focus (true) and Manual.
func (c *PanasonicClient) SetAutoFocus(auto bool) error {
	cmd := "D10"
	if auto {
		cmd = "D11"
	}
	_, err := c.camGet(cmd)
	return err
}

// Snapshot fetches one JPEG frame from the camera.
func (c *PanasonicClient) Snapshot() ([]byte, error) {
	uri := fmt.Sprintf("/cgi-bin/view.cgi?action=snapshot&n=%d", time.Now().UnixMilli())
	url := fmt.Sprintf("http://%s:%s%s", c.Host, c.Port, uri)
	resp, err := c.authedGet(url, uri)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// Panasonic positions are raw hex units; the camera's own convergence and repeated reads aren't
// bit-exact, hence a small tolerance on each axis.
const panasonicTolerance = 6

func (c *PanasonicClient) CloseEnough(a, b Position) bool {
	return abs(a.Pan-b.Pan) <= panasonicTolerance && abs(a.Tilt-b.Tilt) <= panasonicTolerance && abs(a.Zoom-b.Zoom) <= panasonicTolerance
}

func (c *PanasonicClient) SupportsFocus() bool { return true }

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}
