/** The rows of the Ask AI "@" picker on the phone, from the app's own searches (the web's `mentionOptions.ts`). */
import { useMemo } from 'react'

import { mentionOptions, type MentionOption } from '../data/assistant-composer'
import { identifier } from '../data/tasks'
import { useMentionPeople, useProjects } from '../queries'
import { useDebounced } from './debounced'
import { usePageSearch, useRecentPages } from './docs'
import { useTaskSearch } from './tasks'

/** The "@" picker's rows for `query` (null: the picker is closed, nothing loads), from the app's own searches. */
export function useMentionOptions(query: string | null): { options: MentionOption[]; loading: boolean } {
  const open = query !== null
  const debounced = useDebounced(query, 150)
  const search = (debounced ?? '').trim()
  const tasks = useTaskSearch(search, open && debounced !== null)
  const pages = usePageSearch(open ? search : '')
  const recent = useRecentPages()
  const projects = useProjects(open)
  const people = useMentionPeople()
  const options = useMemo(() => {
    if (query === null) return []
    const projectList = projects.data ?? []
    return mentionOptions(query, {
      tasks: (tasks.data ?? []).map((task) => ({ id: task.id, title: task.title, key: identifier(task, projectList), project: projectList.find((project) => project.id === task.project_id)?.name })),
      projects: projectList,
      docs: search ? (pages.data ?? []) : (recent.data ?? []),
      people,
    })
  }, [query, search, tasks.data, projects.data, pages.data, recent.data, people])
  return { options, loading: open && (debounced !== query || tasks.isFetching || pages.isFetching) }
}
