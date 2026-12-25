package ws

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dialTestWS(t *testing.T, writeWait time.Duration) (serverClient *Client, done chan struct{}, peer *websocket.Conn) {
	t.Helper()

	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrader.Upgrade(w, r, nil)
		require.NoError(t, err)
		serverClient, done = newWsClient(conn, writeWait)
		close(ready)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	var err error
	peer, _, err = websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = peer.Close() })

	<-ready
	t.Cleanup(func() { _ = serverClient.Close() })
	return serverClient, done, peer
}

func TestClientSendAndRead(t *testing.T) {
	client, done, peer := dialTestWS(t, time.Second)

	require.NoError(t, client.Send(&Message{MsgType: TextMessage, Message: []byte("hello")}))
	mt, payload, err := peer.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	assert.Equal(t, "hello", string(payload))

	require.NoError(t, peer.WriteMessage(websocket.TextMessage, []byte("world")))
	msg, err := client.Read()
	require.NoError(t, err)
	assert.Equal(t, "world", string(msg.Message))

	require.NoError(t, client.Close())
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("writer goroutine did not exit on Close")
	}
	assert.ErrorIs(t, client.Send(&Message{MsgType: TextMessage, Message: []byte("late")}), ErrClosed)
}

func TestClientCloseUnblocksBlockedSend(t *testing.T) {
	client, done, peer := dialTestWS(t, 50*time.Millisecond)
	_ = peer // intentionally never reading

	big := make([]byte, 512*1024)
	sendErr := make(chan error, 1)
	go func() {
		for {
			if err := client.Send(&Message{MsgType: websocket.BinaryMessage, Message: big}); err != nil {
				sendErr <- err
				return
			}
		}
	}()

	time.Sleep(20 * time.Millisecond)
	require.NoError(t, client.Close())

	select {
	case err := <-sendErr:
		assert.ErrorIs(t, err, ErrClosed)
	case <-time.After(time.Second):
		t.Fatal("Close did not unblock Send")
	}

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("done did not close after Close")
	}
}
