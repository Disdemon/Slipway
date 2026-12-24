// The API reference as OpenAPI, for tools that make a client from it.
import doc from '../../../internal/api/openapi.json'

export const GET = () => new Response(JSON.stringify(doc), { headers: { 'Content-Type': 'application/json' } })
