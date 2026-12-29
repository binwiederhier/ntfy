package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/skip2/go-qrcode"
)

// qrImageSize is the edge length in pixels of the generated PNG. Large enough to scan
// reliably from a screen or printed page, small enough to keep responses fast.
const qrImageSize = 512

// handleQR renders a QR code image that lets a phone subscribe to a topic by scanning it.
// The code encodes the subscribe URL of the topic (https://<base-url>/<topic>) by default,
// or the ntfy:// deep link with ?link=app, which opens the Android/iOS app directly.
// Endpoint: GET /v1/qr?topic=<topic>[&link=app]
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request, v *visitor) error {
	topic := r.URL.Query().Get("topic")
	if !topicRegex.MatchString(topic) {
		return errHTTPBadRequestTopicInvalid
	}
	target, err := s.qrTargetURL(topic, r.URL.Query().Get("link"))
	if err != nil {
		return err
	}
	png, err := qrcode.Encode(target, qrcode.Medium, qrImageSize)
	if err != nil {
		return fmt.Errorf("failed to encode QR code: %w", err)
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600") // Deterministic per topic, safe to cache briefly
	w.Header().Set("Access-Control-Allow-Origin", s.config.AccessControlAllowOrigin)
	if _, err := w.Write(png); err != nil {
		return err
	}
	logvr(v, r).Tag(tagSubscribe).Field("topic", topic).Debug("QR code generated for topic")
	return nil
}

// qrTargetURL builds the string encoded into the QR code. The default is the web
// subscribe URL; link=app yields the ntfy:// deep link handled by the mobile apps.
func (s *Server) qrTargetURL(topic string, link string) (string, error) {
	baseURL := strings.TrimSuffix(s.config.BaseURL, "/")
	if link == "app" {
		u, err := url.Parse(baseURL)
		if err != nil {
			return "", errHTTPInternalError
		}
		return fmt.Sprintf("ntfy://%s/%s", u.Host, topic), nil
	}
	return fmt.Sprintf("%s/%s", baseURL, topic), nil
}
