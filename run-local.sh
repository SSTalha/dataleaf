#!/bin/sh
# Starts Dataleaf for local development: no token, loopback address only.
cd "$(dirname "$0")" && exec go run .
