// Copies ../docs/*.md to src/content/docs in the form Starlight expects. The
// files in docs stay plain Markdown that reads well on GitHub and in the server's
// own manual.
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const docs = join(root, 'docs')
const out = join(root, 'website/src/content/docs')
const repo = 'https://github.com/LeeYudok/dok3search-go'
const base = (process.env.DOCS_BASE ?? '/dok3search-go').replace(/\/$/, '')

rmSync(out, { recursive: true, force: true })
mkdirSync(out, { recursive: true })

function link(target) {
  const [path, hash = ''] = target.split('#')
  const anchor = hash && `#${hash}`
  if (!path || /^[a-z]+:/.test(path)) return target
  const file = resolve(docs, path)
  if (!existsSync(file)) throw new Error(`no such file: ${target}`)
  if (dirname(file) === docs && file.endsWith('.md')) {
    const name = relative(docs, file).slice(0, -3)
    return `${base}/${name === 'index' ? '' : `${name}/`}${anchor}`
  }
  const kind = statSync(file).isDirectory() ? 'tree' : 'blob'
  return `${repo}/${kind}/main/${relative(root, file).replaceAll('\\', '/')}${anchor}`
}

for (const name of readdirSync(docs).filter((f) => f.endsWith('.md'))) {
  const text = readFileSync(join(docs, name), 'utf8')
  // The links before the heading and after the last rule are the page
  // navigation, which the site has of its own.
  const start = /^# (.+)$/m.exec(text)
  if (!start) throw new Error(`${name} has no title`)
  let body = text.slice(start.index + start[0].length).replace(/\n---\n\n(?:이전|다음) · [^\n]*\n*$/, '\n')
  let fenced = false
  body = body
    .split('\n')
    .map((line) => {
      if (line.startsWith('```')) fenced = !fenced
      return fenced ? line : line.replace(/\]\(([^)\s]+)\)/g, (_, target) => `](${link(target)})`)
    })
    .filter((line) => !/^<!-- check: \S+ -->$/.test(line))
    .join('\n')
  const head = ['---', `title: ${JSON.stringify(start[1])}`, `editUrl: ${repo}/edit/main/docs/${name}`, '---', '']
  writeFileSync(join(out, name), head.join('\n') + body)
}
