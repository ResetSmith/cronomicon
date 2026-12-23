import { afterEach, describe, expect, it } from "vitest";
import { cronToHuman } from "./cron";
import { resetTimeForTests, setClock } from "../../utils/datetime";

afterEach(() => resetTimeForTests());

// 2.7.2 (UN-Q8): a cron description's time of day follows the person's clock;
// the expression itself is not touched.
describe("cronToHuman and the clock", () => {
  it("reads 24-hour by default and 12-hour when chosen", () => {
    const daily = cronToHuman("5 2 * * *");
    expect(daily).toContain("02:05");
    setClock("12h");
    const twelve = cronToHuman("5 2 * * *");
    expect(twelve).toContain("2:05 AM");
    expect(twelve).not.toContain("02:05");
    expect(cronToHuman("0 0 * * *")).toContain("12:00 AM");
    expect(cronToHuman("30 12 * * *")).toContain("12:30 PM");
    expect(cronToHuman("0 23 * * *")).toContain("11:00 PM");
  });
});
