package server

// Mistral5MinVersion is the first backsight release that renders the request
// settings Mistral 5 models require. Rollback must not put those models on an
// older binary, or on a development binary whose version cannot be ordered.
const Mistral5MinVersion = "1.17.0"
