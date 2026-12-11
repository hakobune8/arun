import { useReducer } from 'react'
import { ApiError } from './rdadApi'

export type ReadState<T> = { value: T | null; error: unknown; loading: boolean }
type ReadAction<T> =
  | { type: 'start' | 'reset' }
  | { type: 'success'; value: T }
  | { type: 'failure'; error: unknown; discard?: boolean }

export function readAccessLost(error: unknown) {
  return error instanceof ApiError && [401, 403, 404, 410].includes(error.status)
}

function reduce<T>(state: ReadState<T>, action: ReadAction<T>): ReadState<T> {
  switch (action.type) {
    case 'start': return { ...state, error: null, loading: true }
    case 'reset': return { value: null, error: null, loading: true }
    case 'success': return { value: action.value, error: null, loading: false }
    case 'failure': return {
      value: action.discard || readAccessLost(action.error) ? null : state.value,
      error: action.error, loading: false,
    }
  }
}

export function useReadState<T>() {
  return useReducer(reduce<T>, { value: null, error: null, loading: true })
}
