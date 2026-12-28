import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import {
  containerLimitFlags,
  generateRunnerEnv,
  provisionOneLiner,
  provisionDockerRun,
  keyMapDestSpec,
  RUN_TYPES,
  type ProvisionOptions,
} from "./runner-provision";

// The REAL template from backend/deploy — the same bytes the manuals plugin
// publishes at /cronomicon-runner.env.example. Using it here makes these tests
// the drift guard: if the example loses/renames a var the generator patches,
// generateRunnerEnv throws and this suite fails.
const example = readFileSync(
  resolve(dirname(fileURLToPath(import.meta.url)), "../../../backend/deploy/cronomicon-runner.env.example"),
  "utf8",
);

const ORIGIN = "https://cronomicon.example.com";

// The options with nothing chosen.
function defaultProvisionOptions(origin: string): ProvisionOptions {
  return {
    origin,
    token: "<TOKEN>",
    name: "",
    capabilities: [], // auto-detect on the host (override to narrow)
    inventory: "cronomicon",
    keyMode: "none",
    checkout: false,
  };
}

function fullOpts(): ProvisionOptions {
  return {
    origin: ORIGIN,
    token: "crn_reg_test123",
    name: "runner-dc2-07",
    capabilities: ["ansible", "bash"],
    inventory: "local",
    localInventorySrc: "/home/op/inventory.json",
    knownHostsSrc: "/home/op/known_hosts",
    keyMode: "key-map",
    keyMapSpec: "PROD_KEY=/home/op/prod.pem,DB_KEY=/home/op/db.pem",
    caCertSrc: "/home/op/internal-ca.pem",
    maxConcurrent: 8,
    checkout: true,
    checkoutRepos: "https://gitlab.example.com/infra/playbooks.git",
    sandboxMemoryMax: "2G",
    sandboxCpuQuota: "150%",
    sandboxTasksMax: "512",
  };
}

describe("generateRunnerEnv", () => {
  it("patches the defaults into the verbatim example (annotations survive)", () => {
    const env = generateRunnerEnv(example, { ...defaultProvisionOptions(ORIGIN) });
    expect(env).toContain(`CRONOMICON_RUNNER_SERVER=${ORIGIN}`);
    expect(env).toContain("CRONOMICON_RUNNER_REGISTRATION_TOKEN=<TOKEN>");
    expect(env).toContain("CRONOMICON_RUNNER_NAME=runner-01");
    // Default = auto-detect: the capabilities line stays present but inactive
    // (unset ⇒ the agent probes the host's toolchains at startup).
    expect(env).toMatch(/^# CRONOMICON_RUNNER_CAPABILITIES=/m);
    expect(env).not.toMatch(/^CRONOMICON_RUNNER_CAPABILITIES=/m);
    expect(env).toContain("CRONOMICON_RUNNER_INVENTORY=cronomicon");
    expect(env).toContain("CRONOMICON_RUNNER_IDENTITY_FILE=/var/lib/cronomicon-runner/identity.json");
    // Untouched optionals stay commented; the example's annotations survive.
    expect(env).toMatch(/^# CRONOMICON_RUNNER_MAX_CONCURRENT=/m);
    expect(env).toMatch(/^# CRONOMICON_RUNNER_ALLOW_CHECKOUT=/m);
    expect(env).toContain("Keys kept on this runner (the agent holds its OWN keys)");
    // No key custody chosen → known_hosts line deactivated, not deleted.
    expect(env).toMatch(/^# CRONOMICON_RUNNER_KNOWN_HOSTS=/m);
  });

  it("activates every optional the full form sets, with installer dest paths", () => {
    const env = generateRunnerEnv(example, fullOpts());
    expect(env).toContain("CRONOMICON_RUNNER_CAPABILITIES=ansible,bash");
    expect(env).toContain("CRONOMICON_RUNNER_INVENTORY=local");
    expect(env).toContain("CRONOMICON_RUNNER_LOCAL_INVENTORY=/etc/cronomicon-runner/inventory.json");
    expect(env).toContain("CRONOMICON_RUNNER_MAX_CONCURRENT=8");
    expect(env).toContain("CRONOMICON_RUNNER_KNOWN_HOSTS=/var/lib/cronomicon-runner/known_hosts");
    // key-map values are rewritten to the installer's keys/<NAME> destinations.
    expect(env).toContain(
      "CRONOMICON_RUNNER_KEY_MAP=PROD_KEY=/var/lib/cronomicon-runner/keys/PROD_KEY,DB_KEY=/var/lib/cronomicon-runner/keys/DB_KEY",
    );
    expect(env).toContain("CRONOMICON_RUNNER_CA_CERT=/etc/cronomicon-runner/ca.pem");
    expect(env).toContain("CRONOMICON_RUNNER_ALLOW_CHECKOUT=true");
    expect(env).toContain("CRONOMICON_RUNNER_CHECKOUT_REPOS=https://gitlab.example.com/infra/playbooks.git");
    expect(env).toContain("CRONOMICON_RUNNER_CHECKOUT_TOKEN_FILE=/etc/cronomicon-runner/checkout-token");
    // 2.5.7 RK-21: no Vault password file; a job names its password.
    expect(env).not.toMatch(/^CRONOMICON_RUNNER_VAULT_PASSWORD_FILE=/m);
    expect(env).toContain("CRONOMICON_RUNNER_SANDBOX_MEMORY_MAX=2G");
    expect(env).toContain("CRONOMICON_RUNNER_SANDBOX_CPU_QUOTA=150%");
    expect(env).toContain("CRONOMICON_RUNNER_SANDBOX_TASKS_MAX=512");
    // CHECKOUT_TOKEN_FILE was set — the bare-token alternative stays commented.
    expect(env).toMatch(/^# CRONOMICON_RUNNER_CHECKOUT_TOKEN=/m);
  });

  it("key-dir mode activates KEY_DIR and leaves KEY_MAP commented", () => {
    const env = generateRunnerEnv(example, {
      ...defaultProvisionOptions(ORIGIN),
      keyMode: "key-dir",
      keyDirSrc: "/home/op/keys",
      knownHostsSrc: "/home/op/known_hosts",
    });
    expect(env).toContain("CRONOMICON_RUNNER_KEY_DIR=/var/lib/cronomicon-runner/keys");
    expect(env).toMatch(/^# CRONOMICON_RUNNER_KEY_MAP=/m);
  });

  it("does not interpret $-replacement patterns in operator values", () => {
    const env = generateRunnerEnv(example, {
      ...defaultProvisionOptions(ORIGIN),
      name: "a$&b",
      checkout: true,
      checkoutRepos: "https://h/a$$b$'c.git",
    });
    expect(env).toContain("CRONOMICON_RUNNER_NAME=a$&b");
    expect(env).toContain("CRONOMICON_RUNNER_CHECKOUT_REPOS=https://h/a$$b$'c.git");
  });

  it("an explicit capability override activates the var", () => {
    const env = generateRunnerEnv(example, {
      ...defaultProvisionOptions(ORIGIN),
      capabilities: ["bash", "python"],
    });
    expect(env).toContain("CRONOMICON_RUNNER_CAPABILITIES=bash,python");
  });

  it("throws loudly when the template loses a var it patches (drift guard)", () => {
    // The capabilities line must survive in BOTH modes: detect (commentVar +
    // assertVar) and override (setVar).
    const mutilated = example.replace(/^#?\s*CRONOMICON_RUNNER_CAPABILITIES=.*$/m, "");
    expect(() => generateRunnerEnv(mutilated, defaultProvisionOptions(ORIGIN))).toThrow(/drifted/);
    expect(() =>
      generateRunnerEnv(mutilated, { ...defaultProvisionOptions(ORIGIN), capabilities: ["bash"] }),
    ).toThrow(/drifted/);
  });
});

describe("provisionOneLiner", () => {
  it("emits the base command with --download and hostname default — no -c (auto-detect)", () => {
    const cmd = provisionOneLiner(defaultProvisionOptions(ORIGIN));
    expect(cmd).toContain(`curl -fsSL ${ORIGIN}/runner-install.sh | sudo bash -s --`);
    expect(cmd).toContain(`-s ${ORIGIN}`);
    expect(cmd).toContain("-t '<TOKEN>'"); // placeholder is quoted (shell-safe)
    expect(cmd).toContain("-n $(hostname)");
    expect(cmd).not.toContain("-c "); // capabilities auto-detect on the host
    expect(cmd).toContain("--download");
    expect(cmd).not.toContain("--known-hosts");
    expect(cmd).not.toContain("--inventory");
  });

  it("carries every install flag the form sets, incl. checkout + vault (Phase 3)", () => {
    const cmd = provisionOneLiner(fullOpts());
    expect(cmd).toContain("-n runner-dc2-07");
    expect(cmd).toContain("-c ansible,bash");
    expect(cmd).toContain("--inventory local");
    expect(cmd).toContain("--local-inventory /home/op/inventory.json");
    expect(cmd).toContain("--known-hosts /home/op/known_hosts");
    expect(cmd).toContain("--key-map PROD_KEY=/home/op/prod.pem,DB_KEY=/home/op/db.pem");
    expect(cmd).toContain("--ca-cert /home/op/internal-ca.pem");
    expect(cmd).not.toContain("--key-dir"); // mutually exclusive with --key-map
    // Phase 3: checkout rides the one-liner instead of an env merge; no Vault
    // password file since 2.5.7 (RK-21).
    expect(cmd).toContain("--allow-checkout");
    expect(cmd).toContain("--checkout-repos https://gitlab.example.com/infra/playbooks.git");
    expect(cmd).not.toContain("--vault-pass-file");
  });

  it("emits --checkout-token-file when a token source path is given", () => {
    const cmd = provisionOneLiner({
      ...defaultProvisionOptions(ORIGIN),
      checkout: true,
      checkoutTokenFile: "/home/op/deploy-token",
    });
    expect(cmd).toContain("--allow-checkout");
    expect(cmd).toContain("--checkout-token-file /home/op/deploy-token");
    expect(cmd).not.toContain("--vault-pass-file");
  });

});

describe("provisionDockerRun", () => {
  it("pins the published image to the server's release, latest for a dev build", () => {
    const o = defaultProvisionOptions(ORIGIN);
    expect(provisionDockerRun(o, "2.0.2").trim().endsWith("ghcr.io/resetsmith/cronomicon-runner:2.0.2")).toBe(true);
    expect(
      provisionDockerRun({ ...o, capabilities: ["ansible"] }, "2.0.2")
        .trim()
        .endsWith("ghcr.io/resetsmith/cronomicon-runner-fat:2.0.2"),
    ).toBe(true);
    expect(provisionDockerRun(o, "dev").trim().endsWith("ghcr.io/resetsmith/cronomicon-runner:latest")).toBe(true);
  });

  // 2.5.0 C13 (first shipped in 2.5.3): the fat image no longer carries terraform, so a command for a
  // terraform agent says to build an image from it, or to use a host that has it.
  it("says that no published image has terraform when terraform is chosen", () => {
    const o = defaultProvisionOptions(ORIGIN);
    const tf = provisionDockerRun({ ...o, capabilities: ["terraform"] }, "2.5.3");
    expect(tf).toContain("# terraform: no published image has it (2.5.3)");
    expect(tf.trim().endsWith("ghcr.io/resetsmith/cronomicon-runner-fat:2.5.3")).toBe(true);
    expect(provisionDockerRun({ ...o, capabilities: ["ansible"] }, "2.5.3")).not.toContain("terraform");
    expect(provisionDockerRun(o, "2.5.3")).toContain("only the -fat image has ansible.");
  });

  it("default (auto-detect): slim image, no capabilities env, detection note", () => {
    const cmd = provisionDockerRun(defaultProvisionOptions(ORIGIN));
    expect(cmd).toContain("docker volume create cronomicon-runner-data");
    expect(cmd).toContain("--name runner-01");
    expect(cmd).toContain(`-e CRONOMICON_RUNNER_SERVER=${ORIGIN}`);
    expect(cmd).not.toContain("CRONOMICON_RUNNER_CAPABILITIES"); // agent detects in-container
    expect(cmd).toContain("auto-detect");
    expect(cmd).toContain("-v cronomicon-runner-data:/var/lib/cronomicon-runner");
    expect(cmd.trim().endsWith("ghcr.io/resetsmith/cronomicon-runner:latest")).toBe(true);
  });

  it("an explicit capability override rides the env", () => {
    const cmd = provisionDockerRun({ ...defaultProvisionOptions(ORIGIN), capabilities: ["bash", "perl"] });
    expect(cmd).toContain("-e CRONOMICON_RUNNER_CAPABILITIES=bash,perl");
    expect(cmd.trim().endsWith("ghcr.io/resetsmith/cronomicon-runner:latest")).toBe(true);
  });

  it("switches to the fat image when a local-toolchain capability is picked", () => {
    const cmd = provisionDockerRun(fullOpts());
    expect(cmd.trim().endsWith("ghcr.io/resetsmith/cronomicon-runner-fat:latest")).toBe(true);
    expect(cmd).toContain("-e CRONOMICON_RUNNER_INVENTORY=local");
    // Container file paths live on the volume.
    expect(cmd).toContain("-e CRONOMICON_RUNNER_LOCAL_INVENTORY=/var/lib/cronomicon-runner/inventory.json");
    expect(cmd).toContain("-e CRONOMICON_RUNNER_CA_CERT=/var/lib/cronomicon-runner/ca.pem");
    expect(cmd).toContain("-e CRONOMICON_RUNNER_CHECKOUT_TOKEN_FILE=/var/lib/cronomicon-runner/checkout-token");
    expect(cmd).not.toContain("VAULT_PASSWORD_FILE");
    // 2.5.7 RK-16: no core file.
    expect(cmd).toContain("--ulimit core=0");
    expect(cmd).toContain("-e CRONOMICON_RUNNER_SANDBOX_MEMORY_MAX=2G");
  });
});

describe("vocabulary", () => {
  it("RUN_TYPES matches the closed run-type set", () => {
    expect([...RUN_TYPES].sort()).toEqual(["ansible", "bash", "perl", "powershell", "python", "terraform"]);
  });

  it("keyMapDestSpec rewrites source paths to installed key paths", () => {
    expect(keyMapDestSpec("A=/x/a.pem, B=/y/b.key")).toBe(
      "A=/var/lib/cronomicon-runner/keys/A,B=/var/lib/cronomicon-runner/keys/B",
    );
  });

  it("every var the generator patches exists in the real example", () => {
    // Exercise the widest option set against the real template: any rename in
    // the example throws inside generateRunnerEnv (setVar drift guard).
    expect(() => generateRunnerEnv(example, fullOpts())).not.toThrow();
  });
});

// MA-16/MA-24 — a second agent on a machine. The installer gives an instance a
// user, a unit and directories of its own (cronomicon-runner-<name>); the
// artifacts this form generates must point at THOSE, or a hand-placed env file
// would make the second agent read the first one's keys and identity.
describe("an instance", () => {
  const withInstance = (over: Partial<ProvisionOptions> = {}): ProvisionOptions => ({
    ...defaultProvisionOptions("https://cronomicon.example.com"),
    token: "crn_reg_abc",
    instance: "tax",
    ...over,
  });

  it("rides the install command, and names the runner <hostname>-<instance>", () => {
    const cmd = provisionOneLiner(withInstance());
    expect(cmd).toContain("-n $(hostname)-tax");
    expect(cmd).toContain("--instance tax");
    // An explicit name wins; the instance still applies.
    const named = provisionOneLiner(withInstance({ name: "tax-agent" }));
    expect(named).toContain("-n tax-agent");
    expect(named).toContain("--instance tax");
  });

  it("points the env file at the instance's own directories", () => {
    const env = generateRunnerEnv(example, withInstance({ knownHostsSrc: "/tmp/kh", keyMode: "key-dir", keyDirSrc: "/tmp/keys", caCertSrc: "/tmp/ca.pem" }));
    expect(env).toContain("CRONOMICON_RUNNER_IDENTITY_FILE=/var/lib/cronomicon-runner-tax/identity.json");
    expect(env).toContain("CRONOMICON_RUNNER_KNOWN_HOSTS=/var/lib/cronomicon-runner-tax/known_hosts");
    expect(env).toContain("CRONOMICON_RUNNER_KEY_DIR=/var/lib/cronomicon-runner-tax/keys");
    expect(env).toContain("CRONOMICON_RUNNER_CA_CERT=/etc/cronomicon-runner-tax/ca.pem");
    // Nothing active in it points at the default agent's directories.
    const active = env.split("\n").filter((l) => !l.trimStart().startsWith("#"));
    expect(active.some((l) => /cronomicon-runner\/(identity|known_hosts|keys|ca\.pem)/.test(l))).toBe(false);
    expect(keyMapDestSpec("prod=/k1", "tax")).toBe("prod=/var/lib/cronomicon-runner-tax/keys/prod");
  });

  it("changes nothing when it is absent", () => {
    const base = withInstance({ instance: undefined });
    for (const none of [undefined, "", "  "]) {
      const o = withInstance({ instance: none });
      expect(provisionOneLiner(o)).toBe(provisionOneLiner(base));
      expect(generateRunnerEnv(example, o)).toBe(generateRunnerEnv(example, base));
    }
    expect(provisionOneLiner(base)).toContain("-n $(hostname) ");
    expect(provisionOneLiner(base)).not.toContain("--instance");
  });

  // Not the default agent's artifacts: on the machine this field is for, those
  // would overwrite the first agent's configuration.
  it("generates nothing while the name is invalid", () => {
    for (const bad of ["Tax", "x; rm -rf /", "tax-dept-east12"]) {
      const o = withInstance({ instance: bad });
      expect(provisionOneLiner(o).startsWith("#")).toBe(true);
      expect(provisionOneLiner(o)).not.toContain("curl");
      expect(() => generateRunnerEnv(example, o)).toThrow(/instance name is not valid/);
    }
  });

  // A container is a machine of its own: one agent, the default layout.
  it("is ignored by the container command", () => {
    expect(provisionDockerRun(withInstance())).toBe(provisionDockerRun(withInstance({ instance: undefined })));
  });
});

// 2.3.1 — limits for an agent and everything it runs. The install command
// carries them as the installer's flags (written into the unit); the container
// command as the runtime's own. The env file has no variable for them.
describe("resource limits", () => {
  const withLimits = (over: Partial<ProvisionOptions> = {}): ProvisionOptions => ({
    ...defaultProvisionOptions("https://cronomicon.example.com"),
    token: "crn_reg_abc",
    limits: { memoryMax: "4G", cpuQuota: "200%", tasksMax: "1024" },
    ...over,
  });

  it("ride the install command as the installer's three flags", () => {
    expect(provisionOneLiner(withLimits())).toContain("--memory-max 4G --cpu-quota 200% --tasks-max 1024");
    expect(provisionOneLiner(withLimits({ instance: "tax" }))).toContain("--instance tax --memory-max 4G --cpu-quota 200% --tasks-max 1024");
    expect(provisionOneLiner(withLimits({ limits: { cpuQuota: "150%" } }))).toMatch(/ --cpu-quota 150%( |$)/);
  });

  it("change nothing when none is set", () => {
    const base = provisionOneLiner(withLimits({ limits: undefined }));
    expect(base).not.toMatch(/--(memory-max|cpu-quota|tasks-max)/);
    expect(provisionOneLiner(withLimits({ limits: {} }))).toBe(base);
    expect(provisionOneLiner(withLimits({ limits: { memoryMax: " ", cpuQuota: "", tasksMax: "" } }))).toBe(base);
  });

  it("yield no install command while one is not what the installer takes", () => {
    for (const bad of ["4GB", "0", "4G; reboot", "$(id)"]) {
      const cmd = provisionOneLiner(withLimits({ limits: { memoryMax: bad } }));
      expect(cmd.startsWith("#"), bad).toBe(true);
      expect(cmd).toMatch(/resource limit is not valid/);
    }
  });

  it("are not in the env file", () => {
    expect(generateRunnerEnv(example, withLimits())).toBe(generateRunnerEnv(example, withLimits({ limits: undefined })));
  });

  // A container has no unit. The same three limits are docker's own flags
  // there; each spelling below was accepted by Docker 29 (2026-10-08).
  it("become the runtime's own flags in the container command", () => {
    expect(containerLimitFlags({ memoryMax: "4G", cpuQuota: "200%", tasksMax: "1024" })).toEqual([
      "--memory 4g",
      "--memory-swap 4g",
      "--cpus 2",
      "--pids-limit 1024",
    ]);
    const cmd = provisionDockerRun(withLimits());
    expect(cmd).toContain("--restart unless-stopped --stop-timeout 300 --ulimit core=0 \\\n  --memory 4g --memory-swap 4g --cpus 2 --pids-limit 1024 \\\n  -e ");
    // The installer's flags are not docker's.
    expect(cmd).not.toMatch(/--(memory-max|cpu-quota|tasks-max)/);
  });

  it("translate each unit: memory suffixes to docker's, a CPU percentage to a count of CPUs", () => {
    const mem = (v: string) => containerLimitFlags({ memoryMax: v });
    expect(mem("512M")).toEqual(["--memory 512m", "--memory-swap 512m"]);
    expect(mem("64K")).toEqual(["--memory 64k", "--memory-swap 64k"]);
    expect(mem("2T")).toEqual(["--memory 2t", "--memory-swap 2t"]);
    expect(mem("4294967296")).toEqual(["--memory 4294967296", "--memory-swap 4294967296"]); // bytes in both
    const cpu = (v: string) => containerLimitFlags({ cpuQuota: v });
    expect(cpu("150%")).toEqual(["--cpus 1.5"]);
    expect(cpu("125%")).toEqual(["--cpus 1.25"]);
    expect(cpu("100%")).toEqual(["--cpus 1"]);
    expect(cpu("1000%")).toEqual(["--cpus 10"]);
    expect(cpu("50%")).toEqual(["--cpus 0.5"]);
    expect(cpu("1%")).toEqual(["--cpus 0.01"]);
    expect(cpu("7%")).toEqual(["--cpus 0.07"]);
  });

  // Swap off, always: left out, docker gives the container as much swap again
  // as its memory, and a run over the limit is slowed where it should stop.
  it("never write a memory limit without the swap limit equal to it", () => {
    for (const v of ["4G", "512M", "8388608K", "1T", "6291456"]) {
      const flags = containerLimitFlags({ memoryMax: v });
      expect(flags).toHaveLength(2);
      expect(flags[1]).toBe(flags[0].replace("--memory ", "--memory-swap "));
    }
    expect(containerLimitFlags({ cpuQuota: "200%", tasksMax: "64" }).join(" ")).not.toContain("--memory");
  });

  it("leave the container command as it was when none is set", () => {
    const base = provisionDockerRun(withLimits({ limits: undefined }));
    expect(base).not.toMatch(/--(memory|cpus|pids-limit)/);
    expect(provisionDockerRun(withLimits({ limits: {} }))).toBe(base);
    expect(provisionDockerRun(withLimits({ limits: { memoryMax: "  ", cpuQuota: "" } }))).toBe(base);
    expect(containerLimitFlags(undefined)).toEqual([]);
  });

  it("yield no container command while one is not valid", () => {
    for (const bad of ["4GB", "4g", "0", "4G --privileged", "$(id)"]) {
      const cmd = provisionDockerRun(withLimits({ limits: { memoryMax: bad } }));
      expect(cmd.startsWith("#"), bad).toBe(true);
      expect(cmd).not.toContain("docker run");
    }
  });
});
