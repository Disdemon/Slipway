// openapi-typescript writes with TypeScript's own library, which TypeScript 7
// no longer has, so it gets one of its own.
function readPackage(pkg) {
  if (pkg.name === 'openapi-typescript') {
    delete pkg.peerDependencies.typescript
    pkg.dependencies.typescript = '~5.9.3'
  }
  return pkg
}

module.exports = { hooks: { readPackage } }
