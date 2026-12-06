// Connect the engine's Unix socket to the test host's stdin/stdout JSON-RPC transport.
import { createServer } from 'node:net'

const server = createServer(socket => {
  socket.pipe(process.stdout, { end: false })
  process.stdin.pipe(socket)
  socket.on('close', () => server.close())
})
server.listen(process.argv[2], () => process.stdout.write('listening\n'))
process.stdin.on('end', () => server.close())
