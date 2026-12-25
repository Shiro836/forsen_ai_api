package ws

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var ErrClosed = errors.New("ws is closed")

const writeTimeout = 10 * time.Second

// Upgrader keeps gorilla's default origin check: an Origin header must match
// the request host, no Origin header passes. Every client page opens its
// socket against window.location.host, so this holds on each of our hosts.
var Upgrader = websocket.Upgrader{}

const TextMessage = websocket.TextMessage

type Message struct {
	MsgType int
	Message []byte
}

type Client struct {
	conn *websocket.Conn

	writeChan chan *Message
	readChan  chan *Message
	closedCh  chan struct{}

	closeOnce sync.Once
	writeWait time.Duration
}

func (ws *Client) Close() error {
	var err error
	ws.closeOnce.Do(func() {
		metrics.WebSocketConnections.Dec()
		close(ws.closedCh)
		err = ws.conn.Close()
	})
	return err
}

func NewWsClient(conn *websocket.Conn) (client *Client, done chan struct{}) {
	return newWsClient(conn, writeTimeout)
}

func newWsClient(conn *websocket.Conn, writeWait time.Duration) (client *Client, done chan struct{}) {
	client = &Client{
		conn: conn,

		writeChan: make(chan *Message, 5),
		readChan:  make(chan *Message),
		closedCh:  make(chan struct{}),
		writeWait: writeWait,
	}

	metrics.WebSocketConnections.Inc()

	done = make(chan struct{})

	go func() {
		defer close(client.readChan)
		defer client.Close()

		for {
			msg := &Message{}
			var err error

			msg.MsgType, msg.Message, err = conn.ReadMessage()
			if err != nil {
				break
			}

			select {
			case client.readChan <- msg:
			case <-client.closedCh:
				return
			}
		}
	}()

	go func() {
		defer close(done)
		defer client.Close()

		for {
			select {
			case <-client.closedCh:
				return
			case msg := <-client.writeChan:
				if client.writeWait > 0 {
					_ = conn.SetWriteDeadline(time.Now().Add(client.writeWait))
				}
				if err := conn.WriteMessage(msg.MsgType, msg.Message); err != nil {
					fmt.Println("write err:", err)
					return
				}
			}
		}
	}()

	return client, done
}

func (ws *Client) Send(msg *Message) error {
	select {
	case <-ws.closedCh:
		return ErrClosed
	default:
	}

	select {
	case ws.writeChan <- msg:
		return nil
	case <-ws.closedCh:
		return ErrClosed
	}
}

func (ws *Client) Read() (*Message, error) {
	msg, ok := <-ws.readChan
	if !ok {
		return nil, ErrClosed
	}

	return msg, nil
}

// use it when you don't need to read messages
func (ws *Client) DrainRead() {
	for {
		_, err := ws.Read()
		if err != nil {
			return
		}
	}
}
