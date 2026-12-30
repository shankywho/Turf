import { describe, expect, it } from "vitest";
import { contrastInk, hexToRgba, parseHex } from "./color";

describe("color utilities", () => {
  it("parses valid 6-digit hex colors and rejects malformed values", () => {
    expect(parseHex("#C94A38")).toEqual({ r: 201, g: 74, b: 56 });
    expect(parseHex("2d6a7b")).toEqual({ r: 45, g: 106, b: 123 });
    expect(parseHex("#FFF")).toBeNull();
    expect(parseHex("invalid")).toBeNull();
  });

  it("picks accessible light or dark foreground ink based on luminance", () => {
    expect(contrastInk("#1F1E1A")).toBe("#FAF9F6"); // dark ink bg -> light text
    expect(contrastInk("#2D6A7B")).toBe("#FAF9F6"); // deep teal -> light text
    expect(contrastInk("#F6F5F1")).toBe("#1F1E1A"); // warm paper -> dark text
    expect(contrastInk("#E8C547")).toBe("#1F1E1A"); // light ochre -> dark text
  });

  it("converts hex to rgba with fallback", () => {
    expect(hexToRgba("#C94A38", 0.5)).toBe("rgba(201, 74, 56, 0.5)");
    expect(hexToRgba("bad", 0.2)).toBe("rgba(31, 30, 26, 0.2)");
  });
});
