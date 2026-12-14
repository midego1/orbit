/**
 * Registers the DOM globals. This is its own preload, listed before `setup.ts`, because react-dom looks for `window`
 * and `document` once, when it is first loaded: without them it decides the `input` event is unsupported and ignores
 * `change` events on text inputs. In one file Bun loads `@testing-library/react` (and with it react-dom) before
 * the registration runs, whatever the order of the imports.
 */
import { TransformStream, WritableStream } from 'node:stream/web'
import { GlobalRegistrator } from '@happy-dom/global-registrator'

GlobalRegistrator.register({ url: 'http://localhost/' })
// happy-dom's TransformStream and WritableStream are Node's stream.Transform and stream.Writable, not the web classes:
// streaming clients (the AG-UI runtime of Ask AI) extend them when they load, so they get the web ones.
for (const [name, value] of Object.entries({ TransformStream, WritableStream })) {
  Object.defineProperty(globalThis, name, { configurable: true, writable: true, value })
}

// happy-dom has no layout. A virtual list (TanStack Virtual) mounts the lines that fit its scroller, so the scroller
// is tall and each line is 1px high: every line is in the DOM, and line N starts at N px.
Object.defineProperty(HTMLElement.prototype, 'offsetHeight', {
  configurable: true,
  get(this: HTMLElement) { return 'virtualScroller' in this.dataset ? 100_000 : 'index' in this.dataset ? 1 : 0 },
})
