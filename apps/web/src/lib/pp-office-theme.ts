/* eslint-disable lingui/no-unlocalized-strings -- CSS names and values */
/**
 * This app's look, for the PP Office editor: its shadcn tokens as they resolve
 * right now (so light or dark is whatever is on screen), and the editor's own
 * names derived from them. PP Office takes literal CSS values only, no `var()`.
 */
export function ppOfficeTheme(mode: string | undefined): Record<string, string> {
  const css = getComputedStyle(document.documentElement);
  const token = (name: string) => css.getPropertyValue(name).trim();
  const primary = token("--primary");
  const surface = token("--popover");
  const mix = (share: number, other: string) =>
    `color-mix(in oklab, ${primary} ${share}%, ${other})`;
  const theme = {
    background: token("--background"),
    foreground: token("--foreground"),
    popover: surface,
    primary,
    primaryForeground: token("--primary-foreground"),
    accent: token("--accent"),
    mutedForeground: token("--muted-foreground"),
    border: token("--border"),
    input: token("--input"),
    // The editor draws its cell selection with this; our ring is a faint grey.
    ring: primary,
    destructive: token("--destructive"),
    radius: token("--radius"),
    brandInk: mix(75, token("--foreground")),
    brandSoft: mix(14, surface),
    toolbarBg: token("--muted"),
    controlActive: mix(18, surface),
    // PP Office serves this family itself.
    font: '"Noto Sans", sans-serif',
  };
  return mode ? { ...theme, mode } : theme;
}
