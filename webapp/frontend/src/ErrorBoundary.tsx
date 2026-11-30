// What shows in place of what failed as it was drawn, rather than nothing:
// React takes away everything under a component that throws while it
// renders, the whole app when nothing catches it, leaving a blank window.
// Each tab's page is caught on its own (App.tsx), its dialogs with it, as a
// portal's errors go up to where it was opened, so the tab bar stays and
// another tab or address shows as ever; the app as a whole is caught too
// (main.tsx), for what fails outside a page. React writes the error and the
// components it went through to the browser's console.

import { Component, type ReactNode } from 'react'
import ErrorBanner from './ErrorBanner'
import { pageHash } from './address'

type Props = {
  children: ReactNode
  // What failed shows again once this changes, such as the page's address
  // as the person goes elsewhere.
  resetKey?: string
  fallback: (error: unknown, retry: () => void) => ReactNode
}

type State = { failed: boolean; error: unknown; resetKey?: string }

export default class ErrorBoundary extends Component<Props, State> {
  constructor(props: Props) {
    super(props)
    this.state = { failed: false, error: null, resetKey: props.resetKey }
  }

  static getDerivedStateFromError(error: unknown): Partial<State> {
    return { failed: true, error }
  }

  static getDerivedStateFromProps(props: Props, state: State): Partial<State> | null {
    return props.resetKey !== state.resetKey ? { resetKey: props.resetKey, failed: false, error: null } : null
  }

  retry = () => this.setState({ failed: false, error: null })

  render() {
    return this.state.failed ? this.props.fallback(this.state.error, this.retry) : this.props.children
  }
}

const failure = (what: string, error: unknown) =>
  `${what} stopped on an error: ${error instanceof Error ? error.message : String(error)}. The browser's console has where.`

// A tab's page that failed: drawn anew, or left for the list of flows.
export function PageFailed({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  return (
    <div className="flows-page">
      <ErrorBanner error={failure('This page', error)} />
      <p className="flows">
        <button type="button" className="link-button" onClick={onRetry}>
          Try again
        </button>
        {' · '}
        <a href={pageHash('#/')}>Back to every flow</a>
      </p>
    </div>
  )
}

// The app failing outside any page, which only loading it again mends.
export function AppFailed({ error }: { error: unknown }) {
  return (
    <div className="flows-page">
      <ErrorBanner error={failure('Spoletta', error)} />
      <p className="flows">
        <button type="button" className="link-button" onClick={() => window.location.reload()}>
          Load it again
        </button>
      </p>
    </div>
  )
}
