// What the build secrets integration test builds with Railpack: the build
// records what it got, so the test can check it and then look for the secret
// in the image.
const { createHash, randomBytes } = require('crypto')
const { writeFileSync } = require('fs')

const token = process.env.BUILD_TOKEN
if (!token) throw new Error('BUILD_TOKEN is not set')
writeFileSync('token.sha256', createHash('sha256').update(token).digest('hex') + '\n')
writeFileSync('plain', process.env.PLAIN_VALUE || '')
// Changes only when this step runs again.
writeFileSync('stamp', randomBytes(16).toString('hex'))
// The agent masks this in the build log.
console.log('token is ' + token)
