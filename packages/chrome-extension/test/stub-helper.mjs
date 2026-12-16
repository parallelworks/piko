#!/usr/bin/env node
// Stands in for piko's local helper: the browser starts it for the extension,
// and it passes the native messaging frames both ways, unchanged, to the
// socket that the browser test listens on.
import { connect } from 'node:net'

const socket = connect(process.env.PIKO_STUB_SOCKET)
process.stdin.pipe(socket)
socket.pipe(process.stdout)
socket.on('close', () => process.exit(0))
process.stdin.on('end', () => socket.end())
