import { createElement, lazy, useState, type ComponentType } from 'react'
import { needed } from './needed'

// Parts of the dashboard in files of their own, so that opening it does not
// wait for all of them. They are fetched once the open page is there, and one
// that has come is shown at once: React.lazy alone would blink even then.

type Load = () => Promise<unknown>
const waiting: Load[] = []
let started = false
// One that does not come is asked for again when it is needed.
const get = (load: Load) => void load().catch(() => {})

// later is a part in its own file. A big one that few need is rare: it is
// fetched when somebody opens it.
export function later<M, K extends keyof M>(load: () => Promise<M>, name: K, rare = false): M[K] {
  type Props = Record<string, unknown>
  let here: ComponentType<Props> | undefined
  const fetch = async () => (here = (await load())[name] as ComponentType<Props>)
  const Lazy = lazy(async () => ({ default: await needed(fetch) }))
  if (started && !rare) get(fetch)
  else if (!rare) waiting.push(fetch)
  // The choice is kept, or the part would start over when its file comes.
  const Later = (props: Props) => createElement(useState(() => here ?? Lazy)[0], props)
  return Later as M[K]
}

// fetchRest gets everything that is left, a moment after the start.
export function fetchRest() {
  const t = window.setTimeout(() => {
    started = true
    waiting.splice(0).forEach(get)
  }, 2500)
  return () => window.clearTimeout(t)
}
