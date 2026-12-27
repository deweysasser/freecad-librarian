// Package docs has those documents that the server gives to programs and to who writes them.
package docs

import _ "embed" // for the documents

// API is the guide to writing a program against the API.
//
//go:embed api.md
var API []byte

// LLMs tells a language model what this server is, and where to read on. See https://llmstxt.org.
//
//go:embed llms.txt
var LLMs []byte
