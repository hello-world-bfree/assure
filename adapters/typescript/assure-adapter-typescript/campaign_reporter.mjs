import { writeFileSync } from "node:fs";

// This changes what only vitest's own objects can change, and writes the errors that its JSON report
// leaves out: those of a describe block's hooks, and those that belong to no test, such as an
// unhandled rejection or a worker that died.
export default class {
  onInit(vitest) {
    const file = process.env.ASSURE_CAMPAIGN_FILE;
    // Vitest matches a path argument as a substring, so other test files can match it too.
    const all = vitest.specifications.globTestSpecifications.bind(vitest.specifications);
    vitest.specifications.globTestSpecifications = async (filters) =>
      (await all(filters)).filter((s) => s.moduleId === file);
    const declaration = process.env.ASSURE_CAMPAIGN_DECLARATION;
    if (declaration) {
      // Vitest runs only files that a project includes, and the driver must run once.
      const holds = (p) => declaration.startsWith(p.config.root.replace(/\/*$/, "/"));
      const chosen = vitest.projects.find(holds) ?? vitest.projects[0];
      for (const project of vitest.projects) {
        project.config.include = project === chosen ? [file.replace(/[\\*?[\]{}()!+@|]/g, "\\$&")] : [];
        project.config.exclude = [];
        project.config.includeSource = [];
      }
    }
    // Vitest does not pass --hookTimeout on to the projects of a config.
    for (const project of vitest.projects) {
      project.config.hookTimeout = 0;
    }
    // The project's filters could hide the scope.
    const coverage = vitest.coverageProvider?.options;
    if (coverage) {
      delete coverage.include;
      delete coverage.thresholds;
      coverage.exclude = ["**/node_modules/**"];
    }
  }

  onTestRunEnd(modules, errors) {
    const text = (e) => String(e?.stack || e?.message || e);
    const hooks = modules.flatMap((m) => [...m.children.allSuites()].flatMap((s) => s.errors()));
    writeFileSync(
      process.env.ASSURE_CAMPAIGN_ERRORS,
      JSON.stringify({ hooks: hooks.map(text), unhandled: errors.map(text) }),
    );
  }
}
