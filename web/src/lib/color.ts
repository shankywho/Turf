export interface RGB {
  r: number;
  g: number;
  b: number;
}

const HEX_RE = /^#?([0-9a-fA-F]{6})$/;

export function parseHex(hex: string): RGB | null {
  const match = HEX_RE.exec(hex.trim());
  if (!match) return null;
  const num = parseInt(match[1], 16);
  return {
    r: (num >> 16) & 255,
    g: (num >> 8) & 255,
    b: num & 255,
  };
}

export function relativeLuminance(rgb: RGB): number {
  const toLinear = (c: number) => {
    const s = c / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * toLinear(rgb.r) + 0.7152 * toLinear(rgb.g) + 0.0722 * toLinear(rgb.b);
}

/**
 * Returns high-contrast ink (#FAF9F6 light or #1F1E1A dark) for text/icons on a matte tile color.
 */
export function contrastInk(hex: string): string {
  const rgb = parseHex(hex);
  if (!rgb) return "#1F1E1A";
  return relativeLuminance(rgb) < 0.36 ? "#FAF9F6" : "#1F1E1A";
}

export function hexToRgba(hex: string, alpha: number): string {
  const rgb = parseHex(hex);
  if (!rgb) return `rgba(31, 30, 26, ${alpha})`;
  return `rgba(${rgb.r}, ${rgb.g}, ${rgb.b}, ${alpha})`;
}
