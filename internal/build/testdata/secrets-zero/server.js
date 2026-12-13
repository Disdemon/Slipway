const http = require('http')

http.createServer((req, res) => res.end('built by railpack\n')).listen(process.env.PORT || 3000)
