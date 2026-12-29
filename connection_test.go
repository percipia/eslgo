/*
 * Copyright (c) 2020 Percipia
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 *
 * Contributor(s):
 * Andrew Querol <aquerol@percipia.com>
 */
package eslgo

import (
	"bufio"
	"context"
	"github.com/percipia/eslgo/command"
	"github.com/stretchr/testify/assert"
	"net"
	"sync"
	"testing"
	"time"
)

func TestConn_SendCommand(t *testing.T) {
	server, client := net.Pipe()
	connection := newConnection(client, false, DefaultOptions)
	defer connection.Close()
	defer server.Close()
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	serverReader := bufio.NewReader(server)
	defer serverReader.Discard(serverReader.Buffered())

	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		response, err := connection.SendCommand(ctx, command.Auth{
			Password: "test1234",
		})
		assert.Nil(t, err)
		assert.NotNil(t, response)
		assert.True(t, response.IsOk())
		assert.Equal(t, "+OK Job-UUID: c7709e9c-1517-11dc-842a-d3a3942d3d63", response.GetHeader("Reply-Text"))
		wait.Done()
	}()

	// This is sorta lazy, we should be reading until the proper deliminator of \r\n\r\n
	incomingCommand, err := serverReader.ReadString('\r')
	assert.Nil(t, err)
	assert.Equal(t, "auth test1234\r", incomingCommand)

	_, err = server.Write([]byte("Content-Type: command/reply\r\nReply-Text: +OK Job-UUID: c7709e9c-1517-11dc-842a-d3a3942d3d63\r\n\r\n"))
	assert.Nil(t, err)
	wait.Wait()
}

func TestReceiveLoop_UnexpectedEOF(t *testing.T) {
	server, client := net.Pipe()

	disconnected := make(chan struct{})
	opts := DefaultInboundOptions
	opts.Password = "ClueCon"
	opts.OnDisconnect = func() {
		close(disconnected)
	}

	connection := newConnection(client, false, opts.Options)
	go connection.disconnectLoop(opts.OnDisconnect)

	// Send auth/request so eslgo is in a normal state, then send a partial
	// response: headers with Content-Length but a truncated body. When the
	// server closes the connection, io.ReadFull returns "unexpected EOF".
	_, err := server.Write([]byte("Content-Type: auth/request\r\n\r\n"))
	assert.NoError(t, err)

	// Give the connection a moment to process the auth request
	time.Sleep(50 * time.Millisecond)

	// Send a response with Content-Length: 100 but only 10 bytes of body,
	// then close the server side to trigger unexpected EOF in io.ReadFull.
	_, err = server.Write([]byte("Content-Type: command/reply\r\nContent-Length: 100\r\n\r\n0123456789"))
	assert.NoError(t, err)
	server.Close()

	select {
	case <-disconnected:
		// onDisconnect fired — this is the expected behavior
	case <-time.After(5 * time.Second):
		t.Fatal("onDisconnect was not called after unexpected EOF")
	}

	connection.Close()
}

func TestReceiveLoop_NoRaceOnEOF(t *testing.T) {
	server, client := net.Pipe()
	connection := newConnection(client, false, DefaultOptions)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		server.Close()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(30 * time.Millisecond)
		connection.Close()
	}()

	wg.Wait()
}

func TestSendCommandPeerDisconnect(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	c := newConnection(client, false, DefaultOptions)
	defer c.Close()
	disconnected := make(chan struct{})
	go c.disconnectLoop(func() { close(disconnected) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := c.SendCommand(ctx, command.Exit{})
		result <- err
	}()

	// Read the complete command, then disconnect without replying.
	if err := server.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(server)
	for _, want := range []string{"exit\r\n", "\r\n"} {
		if got, err := reader.ReadString('\n'); err != nil || got != want {
			t.Fatalf("read %q, %v; want %q", got, err, want)
		}
	}
	server.Close()

	select {
	case err := <-result:
		if err == nil || ctx.Err() != nil {
			t.Fatalf("command error = %v, context error = %v", err, ctx.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("command still waiting after disconnect")
	}
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect callback did not run")
	}
}
