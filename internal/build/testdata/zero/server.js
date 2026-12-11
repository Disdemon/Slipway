// A Node app with no Dockerfile, for zero-config builds: Railpack detects
// it, and it listens on the PORT the image gets.
const http = require('http')

http.createServer((req, res) => res.end('built by railpack\n')).listen(process.env.PORT || 3000)
