package fcm

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMessage_MarshalJSON(t *testing.T) {
	m := &Message{
		Topic: "mytopic",
		Data: map[string]string{
			"b": "2",
			"a": "<1>",
		},
		Android: &AndroidConfig{
			Priority: "high",
		},
		APNS: &APNSConfig{
			Headers: map[string]string{
				"apns-priority": "10",
			},
			Payload: &APNSPayload{
				Aps: &Aps{
					Alert: &ApsAlert{
						Title: "A title",
						Body:  "A body",
					},
					MutableContent: true,
					Sound:          "default",
					ThreadID:       "thread1",
					CustomData: map[string]any{
						"interruption-level": "active",
						"relevance-score":    0.5,
					},
				},
				CustomData: map[string]any{
					"event": "message",
					"a":     "b",
				},
			},
		},
		FID: "fid1",
	}
	b, err := json.Marshal(m)
	require.Nil(t, err)
	expected := `{"topic":"mytopic","data":{"a":"\u003c1\u003e","b":"2"},"android":{"priority":"high"},` +
		`"apns":{"headers":{"apns-priority":"10"},"payload":{"a":"b","aps":{"alert":{"title":"A title","body":"A body"},` +
		`"interruption-level":"active","mutable-content":1,"relevance-score":0.5,"sound":"default","thread-id":"thread1"},` +
		`"event":"message"}},"fid":"fid1"}`
	require.Equal(t, expected, string(b))
}

func TestMessage_MarshalJSON_Background(t *testing.T) {
	m := &Message{
		Topic: "~poll",
		APNS: &APNSConfig{
			Payload: &APNSPayload{
				Aps: &Aps{
					ContentAvailable: true,
				},
				CustomData: map[string]any{
					"event": "keepalive",
				},
			},
		},
	}
	b, err := json.Marshal(m)
	require.Nil(t, err)
	require.Equal(t, `{"topic":"~poll","apns":{"payload":{"aps":{"content-available":1},"event":"keepalive"}}}`, string(b))
}

func TestMessage_MarshalJSON_Empty(t *testing.T) {
	b, err := json.Marshal(&Message{
		FID: "fid1",
	})
	require.Nil(t, err)
	require.Equal(t, `{"fid":"fid1"}`, string(b))

	// An alert without title and body, and a payload without aps, as the Firebase Admin SDK sent them
	b, err = json.Marshal(&APNSPayload{
		Aps: &Aps{
			Alert: &ApsAlert{},
		},
	})
	require.Nil(t, err)
	require.Equal(t, `{"aps":{"alert":{}}}`, string(b))
	b, err = json.Marshal(&APNSPayload{})
	require.Nil(t, err)
	require.Equal(t, `{"aps":null}`, string(b))
}

func TestError_Error(t *testing.T) {
	err := &Error{
		HTTPStatus: 404,
		Code:       CodeUnregistered,
		Message:    "Requested entity was not found.",
	}
	require.Equal(t, "Requested entity was not found.", err.Error())
}
