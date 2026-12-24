// CodeMirror, set up for Editor.tsx, which loads it only when an editor is
// shown.
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import { json } from '@codemirror/lang-json'
import { sql } from '@codemirror/lang-sql'
import { yaml } from '@codemirror/lang-yaml'
import { bracketMatching, HighlightStyle, StreamLanguage, syntaxHighlighting } from '@codemirror/language'
import { dockerFile } from '@codemirror/legacy-modes/mode/dockerfile'
import { nginx } from '@codemirror/legacy-modes/mode/nginx'
import { properties } from '@codemirror/legacy-modes/mode/properties'
import { shell } from '@codemirror/legacy-modes/mode/shell'
import { toml } from '@codemirror/legacy-modes/mode/toml'
import { highlightSelectionMatches, search, searchKeymap } from '@codemirror/search'
import { Annotation, Compartment, EditorState, Prec, type Extension } from '@codemirror/state'
import { EditorView, keymap, lineNumbers, placeholder } from '@codemirror/view'
import { tags as t } from '@lezer/highlight'
import type { Language } from '../Editor'

const languages: Record<Language, () => Extension> = {
  yaml, json, sql,
  dockerfile: () => StreamLanguage.define(dockerFile),
  shell: () => StreamLanguage.define(shell),
  // .env and ini files read like Java's properties.
  ini: () => StreamLanguage.define(properties),
  toml: () => StreamLanguage.define(toml),
  nginx: () => StreamLanguage.define(nginx),
  text: () => [],
}

// The dashboard's own colours, which follow the theme by themselves.
const colour = (name: string) => `var(--color-${name})`

const theme = EditorView.theme({
  // Size, font and background are those of the box around it.
  '&': { minHeight: '0', backgroundColor: 'inherit' },
  '&.cm-focused': { outline: 'none' },
  '.cm-scroller': { fontFamily: 'inherit', lineHeight: 'inherit', backgroundColor: 'inherit', overflow: 'auto' },
  '.cm-content': { padding: '8px 0', caretColor: colour('zinc-100') },
  '.cm-line': { padding: '0 10px' },
  '.cm-gutters': { backgroundColor: 'inherit', color: colour('zinc-600'), border: 'none' },
  '.cm-lineNumbers .cm-gutterElement': { padding: '0 4px 0 10px', minWidth: '2ch' },
  '.cm-placeholder': { color: colour('zinc-600') },
  '.cm-content ::selection, .cm-content::selection': { backgroundColor: 'var(--selection)' },
  '&.cm-focused .cm-matchingBracket, .cm-matchingBracket': { backgroundColor: 'transparent', outline: `1px solid ${colour('accent')}` },
  '&.cm-focused .cm-nonmatchingBracket, .cm-nonmatchingBracket': { backgroundColor: 'transparent', outline: `1px solid ${colour('rose-400')}` },
  '.cm-selectionMatch': { backgroundColor: colour('hover') },
  '.cm-searchMatch': { backgroundColor: 'transparent', outline: `1px solid ${colour('amber-300')}` },
  '.cm-searchMatch-selected': { backgroundColor: 'var(--selection)' },
  '.cm-panels': { backgroundColor: colour('raised'), color: colour('zinc-200'), fontFamily: 'var(--font-sans)' },
  '.cm-panels-top': { borderBottom: `1px solid ${colour('line')}` },
  // It looks like the dashboard's own fields and buttons.
  '.cm-panel.cm-search': { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: '6px', padding: '8px 32px 8px 8px' },
  '.cm-panel.cm-search br': { flexBasis: '100%', content: '""', height: '0' },
  '.cm-panel.cm-search, .cm-panel.cm-search label, .cm-panel.cm-search input, .cm-panel.cm-search button': { fontFamily: 'var(--font-sans)', fontSize: '0.75rem', lineHeight: '1rem', margin: '0' },
  '.cm-panel.cm-search label': { display: 'inline-flex', alignItems: 'center', gap: '4px', color: colour('zinc-400') },
  '.cm-panel.cm-search input[type=checkbox]': { accentColor: colour('accent') },
  '.cm-panel.cm-search button[name=close]': { top: '6px', right: '8px', fontSize: '1rem', color: colour('zinc-400'), padding: '2px 6px' },
  '.cm-textfield': { backgroundColor: colour('canvas'), color: 'inherit', border: `1px solid ${colour('line-strong')}`, borderRadius: '6px', padding: '4px 8px' },
  '.cm-textfield:focus': { outline: `2px solid ${colour('accent')}` },
  '.cm-button': { backgroundImage: 'none', backgroundColor: colour('panel'), border: `1px solid ${colour('line-strong')}`, borderRadius: '6px', padding: '4px 8px' },
  '.cm-button:active': { backgroundImage: 'none', backgroundColor: colour('hover') },
  // On a phone each field shares its row with its own buttons.
  '@media (max-width: 640px)': {
    '.cm-panel.cm-search .cm-textfield': { flex: '1 1 100px', minWidth: '0' },
    '.cm-panel.cm-search button[name=select]': { display: 'none' },
    '.cm-panel.cm-search label': { gap: '3px' },
  },
})

const highlight = HighlightStyle.define([
  { tag: [t.keyword, t.tagName], color: colour('accent-strong') },
  { tag: [t.propertyName, t.definition(t.variableName), t.variableName], color: colour('sky-300') },
  { tag: [t.string, t.special(t.string)], color: colour('emerald-300') },
  { tag: [t.number, t.bool, t.atom, t.null], color: colour('amber-300') },
  { tag: t.comment, color: colour('zinc-500'), fontStyle: 'italic' },
  { tag: [t.punctuation, t.operator, t.meta], color: colour('zinc-400') },
])

export type Options = {
  value: string
  language: Language
  wrap?: boolean
  readOnly?: boolean
  disabled?: boolean
  placeholder?: string
  label: string
}

// The words of the find panel.
const phrases = EditorState.phrases.of({
  next: 'Next', previous: 'Previous', all: 'Select all', replace: 'Replace', 'replace all': 'Replace all',
  'match case': 'Match case', regexp: 'Pattern (regex)', 'by word': 'Whole words',
})

// A change that came from outside is not told back to whoever made it.
const outside = Annotation.define<boolean>()
const unix = (s: string) => s.replace(/\r\n?/g, '\n')

// create puts an editor into a shadow root, where its styles are constructed
// stylesheets: the dashboard's content security policy allows no <style>.
export function create(root: ShadowRoot, o: Options, onChange: (value: string) => void, keys: () => Record<string, () => void>) {
  const settings = new Compartment()
  const of = (o: Options): Extension => [
    languages[o.language](),
    o.wrap ? EditorView.lineWrapping : [],
    EditorState.readOnly.of(!!o.readOnly || !!o.disabled),
    EditorView.editable.of(!o.disabled),
    o.placeholder ? placeholder(o.placeholder) : [],
    EditorView.contentAttributes.of({
      'aria-label': o.label, spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off',
      ...(o.disabled && { 'aria-disabled': 'true' }),
    }),
  ]
  // Before the defaults, which give Ctrl+Enter a new line. Tab is left to the
  // browser, so that the keyboard can leave.
  const own = Prec.highest(EditorView.domEventHandlers({
    keydown: (e) => {
      if (!(e.ctrlKey || e.metaKey)) return false
      const run = keys()[`Mod-${e.key.toLowerCase()}`]
      if (!run) return false
      e.preventDefault()
      run()
      return true
    },
  }))
  const view = new EditorView({
    root,
    parent: root,
    state: EditorState.create({
      doc: o.value,
      extensions: [
        own, lineNumbers(), history(), bracketMatching(), search({ top: true }), phrases, highlightSelectionMatches(),
        keymap.of([...searchKeymap, ...historyKeymap, ...defaultKeymap]),
        theme, syntaxHighlighting(highlight),
        settings.of(of(o)),
        EditorView.updateListener.of((u) => {
          if (u.docChanged && !u.transactions.some((tr) => tr.annotation(outside))) onChange(u.state.doc.toString())
        }),
      ],
    }),
  })
  return {
    view,
    update(next: Options) {
      view.dispatch({ effects: settings.reconfigure(of(next)) })
    },
    setValue(value: string) {
      const now = view.state.doc.toString()
      if (now !== unix(value)) view.dispatch({ changes: { from: 0, to: now.length, insert: value }, annotations: outside.of(true) })
    },
  }
}
