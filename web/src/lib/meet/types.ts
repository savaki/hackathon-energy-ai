// Types for /data/meet.json (shape of web/graphql/meet-query.graphql).
export type ConfidenceBand = 'HIGH' | 'MED' | 'LOW';

export interface MeetPerson {
  name: string;
  title: string;
  company: string;
  icpScore: number; // 0-100
}

export interface MeetProject {
  id: string | null; // links to /radar/project/:id when the project is on the radar
  name: string;
  capacityMW: number;
  stageLabel: string;
  stageColor: string;
  confidence: ConfidenceBand;
  whyNow: string;
}

export interface MeetMoment {
  conference: string;
  city: string;
  date: string; // ISO date of the session/event day
  time: string | null; // display time, e.g. "2:15 PM"
  sessionTitle: string;
}

export interface MeetRow {
  id: string;
  score: number; // blended 0-10 priority
  person: MeetPerson;
  project: MeetProject;
  moment: MeetMoment;
  highlight: boolean;
}

export interface MeetGroup {
  id: string;
  label: string; // "MAR — DTECH DATA CENTERS & AI · SAN ANTONIO"
  conference: string;
  rows: MeetRow[];
}

export interface MeetPage {
  generatedAt: string;
  title: string;
  subtitle: string;
  conferences: string[]; // distinct, for the facet
  groups: MeetGroup[];
}

export async function loadMeetPage(): Promise<MeetPage> {
  const res = await fetch('/data/meet.json');
  if (!res.ok) throw new Error(`meet.json: ${res.status}`);
  const body = await res.json();
  return body.data.meetPage as MeetPage;
}

export function daysOut(iso: string, from: Date = new Date()): number {
  const d = new Date(iso + 'T00:00:00');
  return Math.round((d.getTime() - from.getTime()) / 86_400_000);
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

export function fmtMeetDate(iso: string): string {
  const d = new Date(iso + 'T00:00:00');
  return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
}
