// Game days (docs/gamedays.md). Part of the API types by area (docs/dev-areas.md).
export type GameStep = { where: string; say: string; cmd?: string };
export type GameLab = { before?: GameStep[]; do?: GameStep[]; undo?: GameStep[]; safety?: string[]; wait: string };
export type GameScenario = { id: string; title: string; story: string; level: "easy" | "medium" | "hard"; platforms: string[]; minutes: number; has_sim: boolean; lab?: GameLab; techs?: string[]; teaches?: string };
export type GameChoice = { value: string; label: string; group?: string; platform?: string; layer?: string };
export type GameRun = {
  id: string; scenario: string; mode: "sim" | "lab"; player: string; master?: string; vc: string; vm: string; naa?: string; fabric?: string;
  vars: Record<string, string>; objects: string[]; start: string; end?: string; status: "running" | "solved" | "gave-up" | "stopped"; hints: number; blind?: boolean;
  answer?: { cause: string; where: string; fix: string; root?: string; root_vm?: string; at: string };
  roots?: GameChoice[];
  /** The second root step: the VM behind the root object (value vc/vm). */
  root_vms?: GameChoice[];
  score?: { points: number; max: number; cause_ok: boolean; where_ok: boolean; fix_ok: boolean; root_ok?: boolean; root_vm_ok?: boolean; cause_near?: boolean; minutes: number; lines: string[] };
};
export type GameView = {
  run: GameRun; title: string; level: string; story: string; par: number; hints?: GameClue[]; hints_max: number; fix_options: GameChoice[]; root_ask?: string;
  reveal?: { title: string; root?: string; cause: string; cause_text: string; where: string; fix: string; explain: string; teaches?: string; techs?: string[]; herrings?: string[]; walkthrough?: GameClue[] };
  lab?: GameLab; is_master: boolean;
};
export type PracticeNote = { player: string; objects: string[]; start: string };
export type GameHome = { scenarios: GameScenario[]; layers: GameChoice[]; causes: GameChoice[]; runs: GameView[]; practice: PracticeNote[]; user: string; vcenters?: { name: string; site: string }[] };
export type GameVar = { key: string; label: string; value: string; from: "sanset" | "you"; hint?: string };
export type GamePlan = {
  vm?: string;
  scenario: GameScenario; story: string; fits: boolean; why?: string; vars: GameVar[]; lab?: GameLab; missing?: string[]; warnings?: string[]; releases?: string[];
  devices: { naa: string; platform: string; label: string }[]; naa: string; fabric: string; fabrics: string[]; objects: string[];
};
export type GamePoint = { at: string; state: string; case: string; title: string; hit: boolean };
export type GameCheck = { points: GamePoint[]; detected: boolean; first_at?: string; minutes: number; case?: string; case_text?: string; lines: string[]; pages: { label: string; path: string }[]; normal?: boolean };

/** One step of the way to a game's answer: the page, the number, what it tells. */
export interface GameClue { page?: string; do: string; look: string; means?: string }
