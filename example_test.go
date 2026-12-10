package mimeiter_test

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/foxcpp/go-mimeiter"
)

// ExampleIter walks a multipart message recording the framing bytes and the
// byte range of every part, which is what a message store needs to record
// before it writes each part to backing storage.
func ExampleIter() {
	const msg = "Content-Type: multipart/mixed; boundary=\"sep\"\r\n" +
		"\r\n" +
		"prologue text\r\n" +
		"--sep\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"first body\r\n" +
		"--sep\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"second body\r\n" +
		"--sep--\r\n" +
		"epilogue text\r\n"

	iter, err := mimeiter.New(strings.NewReader(msg))
	if err != nil {
		fmt.Println("new:", err)
		return
	}

	if _, err := iter.ReadHeader(); err != nil {
		fmt.Println("root header:", err)
		return
	}

	if err := iter.EnterMultipart("sep"); err != nil {
		fmt.Println("enter:", err)
		return
	}

	prologue, err := io.ReadAll(iter)
	if err != nil {
		fmt.Println("prologue:", err)
		return
	}
	fmt.Printf("prologue %q\n", prologue)

	for {
		begin, err := iter.NextPart()
		if err != nil {
			fmt.Println("next part:", err)
			return
		}
		if begin.Final {
			fmt.Printf("close-delimiter at %d\n", begin.DelimiterOffset)
			break
		}

		if _, err := iter.ReadHeader(); err != nil {
			fmt.Println("part header:", err)
			return
		}

		bodyStart := iter.Offset()
		if _, err := io.Copy(io.Discard, iter); err != nil {
			fmt.Println("body:", err)
			return
		}

		// Sizes come from offsets, not from counting delimiters.
		fmt.Printf("part at %d, header %d bytes, body %d bytes\n",
			begin.DelimiterOffset,
			bodyStart-begin.DelimiterOffset,
			iter.Offset()-bodyStart)
	}

	epilogue, err := io.ReadAll(iter)
	if err != nil {
		fmt.Println("epilogue:", err)
		return
	}

	if err := iter.ExitMultipart(); err != nil {
		fmt.Println("exit:", err)
		return
	}

	fmt.Printf("epilogue %q\n", epilogue)
	fmt.Println("total", iter.Offset(), "bytes,", iter.Lines(), "lines")

	// Output:
	// prologue "prologue text"
	// part at 62, header 37 bytes, body 10 bytes
	// part at 109, header 37 bytes, body 11 bytes
	// close-delimiter at 157
	// epilogue "epilogue text\r\n"
	// total 183 bytes, 13 lines
}

// ExampleIter_reconstruct shows the identity a caller relies on when it needs
// to reproduce the message exactly.
func ExampleIter_reconstruct() {
	const msg = "Content-Type: multipart/mixed; boundary=\"sep\"\r\n" +
		"\r\n" +
		"--sep\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"body\r\n" +
		"--sep--\r\n"

	iter, err := mimeiter.New(strings.NewReader(msg))
	if err != nil {
		fmt.Println("new:", err)
		return
	}

	var out bytes.Buffer

	if _, err := iter.ReadHeader(); err != nil {
		fmt.Println("root header:", err)
		return
	}
	out.Write(iter.RawHeader())

	if err := iter.EnterMultipart("sep"); err != nil {
		fmt.Println("enter:", err)
		return
	}

	preamble, err := io.ReadAll(iter)
	if err != nil {
		fmt.Println("preamble:", err)
		return
	}
	out.Write(preamble)

	for {
		begin, err := iter.NextPart()
		if err != nil {
			fmt.Println("next part:", err)
			return
		}
		out.Write(begin.RawDelimiter)
		if begin.Final {
			break
		}

		// RawHeader and RawDelimiter are scratch: write them out before the
		// next call replaces them.
		if _, err := iter.ReadHeader(); err != nil {
			fmt.Println("part header:", err)
			return
		}
		out.Write(iter.RawHeader())

		if _, err := io.Copy(&out, iter); err != nil {
			fmt.Println("body:", err)
			return
		}
	}

	tail, err := io.ReadAll(iter)
	if err != nil {
		fmt.Println("epilogue:", err)
		return
	}
	out.Write(tail)

	if err := iter.ExitMultipart(); err != nil {
		fmt.Println("exit:", err)
		return
	}

	fmt.Println(out.String() == msg)

	// Output:
	// true
}
