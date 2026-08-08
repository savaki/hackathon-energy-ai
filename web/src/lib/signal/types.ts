// Types for /data/calendar.json (shape of web/graphql/calendar-query.graphql).
export type EventStatus = 'AGENDA_LIVE' | 'PARTIAL_PARSE' | 'NOT_PUBLISHED' | 'CRAWL_BLOCKED' | 'PAST';

export interface EventHeat {
  kind: 'live' | 'projected' | 'none';
  score: number; // 0-100
  label: string;
}

export interface CalendarEvent {
  id: string;
  name: string;
  organiser: string;
  startsOn: string | null;
  endsOn: string | null;
  city: string;
  status: EventStatus;
  statusNote: string;
  sessionCount: number;
  speakerCount: number;
  icpFits: number;
  heat: EventHeat;
  priorEdition: string | null;
  note: string | null;
  meetLink: boolean;
}

export interface CalendarGroup {
  id: string;
  label: string;
  events: CalendarEvent[];
}

export interface CalendarPage {
  generatedAt: string;
  title: string;
  subtitle: string;
  watchingLabel: string;
  groups: CalendarGroup[];
}

export async function loadCalendarPage(): Promise<CalendarPage> {
  const res = await fetch('/data/calendar.json');
  if (!res.ok) throw new Error(`calendar.json: ${res.status}`);
  const body = await res.json();
  return body.data.calendarPage as CalendarPage;
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

export function dateRange(startsOn: string | null, endsOn: string | null): { month: string; days: string } {
  if (!startsOn) return { month: '—', days: 'TBA' };
  const s = new Date(startsOn + 'T00:00:00');
  if (!endsOn) return { month: MONTHS[s.getMonth()].toUpperCase(), days: String(s.getDate()) };
  const e = new Date(endsOn + 'T00:00:00');
  const days =
    s.getMonth() === e.getMonth()
      ? `${s.getDate()}–${e.getDate()}`
      : `${MONTHS[s.getMonth()]} ${s.getDate()} – ${MONTHS[e.getMonth()]} ${e.getDate()}`;
  return { month: MONTHS[s.getMonth()].toUpperCase(), days };
}

export function daysUntil(iso: string | null): number | null {
  if (!iso) return null;
  return Math.round((new Date(iso + 'T00:00:00').getTime() - Date.now()) / 86_400_000);
}
