// A scope's setup runs by their action (2.5.8 SC-19): the words the scope's
// panel and History share.
export type SetupAction = "prepare" | "prepare_new" | "retire" | "break_glass" | "publish_next";

export const SETUP_ACTION_WORDS: Record<SetupAction, string> = {
  prepare: "Prepare hosts",
  prepare_new: "Prepare new hosts",
  publish_next: "Publish the next CA",
  break_glass: "Install the break-glass key",
  retire: "Retire the static key",
};

/** "Setup: Prepare hosts", or the action itself for one this build does not know. */
export function setupActionWords(action: string): string {
  return SETUP_ACTION_WORDS[action as SetupAction] ?? action;
}
