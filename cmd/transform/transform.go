package transform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	cranelib "github.com/konveyor/crane-lib/transform"
	"github.com/konveyor/crane/cmd/transform/listplugins"
	"github.com/konveyor/crane/cmd/transform/optionals"
	"github.com/konveyor/crane/internal/cli"
	"github.com/konveyor/crane/internal/file"
	"github.com/konveyor/crane/internal/flags"
	"github.com/konveyor/crane/internal/kustomize"
	"github.com/konveyor/crane/internal/plugin"
	internalTransform "github.com/konveyor/crane/internal/transform"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
	genericclioptions "k8s.io/cli-runtime/pkg/genericclioptions"
	"sigs.k8s.io/yaml"
)

var safePluginNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const defaultProgressLineWidth = 80

type Options struct {
	// Two GlobalFlags struct fields are needed
	// 1. cobraGlobalFlags for explicit CLI args parsed by cobra
	// 2. globalFlags for the args merged with values from the viper config file
	cobraGlobalFlags *flags.GlobalFlags
	globalFlags      *flags.GlobalFlags
	// Two Flags struct fields are needed
	// 1. cobraFlags for explicit CLI args parsed by cobra
	// 2. Flags for the args merged with values from the viper config file
	cobraFlags Flags
	Flags
	// Positional arguments for stage selection
	RequestedStages []string
	log             *logrus.Logger
	genericclioptions.IOStreams
}

type Flags struct {
	ExportDir      string   `mapstructure:"export-dir"`
	PluginDir      string   `mapstructure:"plugin-dir"`
	TransformDir   string   `mapstructure:"transform-dir"`
	SkipPlugins    []string `mapstructure:"skip-plugins"`
	OptionalFlags  string   `mapstructure:"optional-flags"`
	StageOptionals []string `mapstructure:"stage-optionals"`
	Overwrite      bool     `mapstructure:"overwrite"`
	// Kustomize arguments
	KustomizeArgs string `mapstructure:"kustomize-args"`
	// Instructions file
	InstructionsFile string `mapstructure:"instructions-file"`
}

// progressLineWidth returns the current terminal width when progress is being
// rendered to a terminal. Tests and redirected output use a conservative
// fallback width so that progress lines remain readable and bounded.
func progressLineWidth(w io.Writer) int {
	file, ok := w.(*os.File)
	if !ok {
		return defaultProgressLineWidth
	}

	width, _, err := term.GetSize(int(file.Fd()))
	if err != nil || width <= 0 {
		return defaultProgressLineWidth
	}
	return width
}

// formatProgressLine keeps an in-place progress update within width columns.
// The stage and filename are the only variable-width parts, so both are
// shortened as needed while preserving the progress counters.
func formatProgressLine(stageName string, processed, total int, filename string, width int) string {
	if width <= 0 {
		width = defaultProgressLineWidth
	}

	pct := 0
	if total > 0 {
		pct = processed * 100 / total
	}
	metadata := fmt.Sprintf("[%%s %d/%d] %d%%%%  ", processed, total, pct)
	maxStageLen := width - len(fmt.Sprintf(metadata, "")) - 1
	stageName = truncateProgressText(stageName, maxStageLen)
	prefix := fmt.Sprintf(metadata, stageName)
	return truncateProgressText(prefix+truncateProgressText(filename, width-len(prefix)), width)
}

func truncateProgressText(text string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}

	runes := []rune(text)
	if len(runes) <= maxLen {
		return text
	}
	if maxLen == 1 {
		return string(runes[:1])
	}
	return string(runes[:maxLen-1]) + "…"
}

func (o *Options) Complete(c *cobra.Command, args []string) error {
	// Store positional arguments as requested stages
	o.RequestedStages = args
	o.globalFlags.SetCmdName("transform")
	logger, err := o.globalFlags.GetLoggerOrDefault()
	if err != nil {
		return err
	}
	o.log = logger
	return nil
}

func (o *Options) Validate() error {
	log := o.log

	exportDir, err := filepath.Abs(o.ExportDir)
	if err != nil {
		log.Debugf("Failed to resolve export-dir %q: %v", o.ExportDir, err)
		return fmt.Errorf("resolving export-dir %q: %w", o.ExportDir, err)
	}
	o.ExportDir = exportDir
	info, err := os.Stat(o.ExportDir)
	if err != nil {
		if os.IsNotExist(err) {
			log.Debugf("Export directory %q does not exist", o.ExportDir)
			return fmt.Errorf("export-dir %q does not exist", o.ExportDir)
		}
		log.Debugf("Export directory %q is not accessible: %v", o.ExportDir, err)
		return fmt.Errorf("export-dir %q is not accessible: %v", o.ExportDir, err)
	}
	if !info.IsDir() {
		log.Debugf("Export path %q is not a directory", o.ExportDir)
		return fmt.Errorf("export-dir %q is not a directory", o.ExportDir)
	}
	return nil
}

func (o *Options) Run() error {
	return o.run()
}

// getPluginCompletions returns a completion function that suggests available plugin names
func getPluginCompletions(f *flags.GlobalFlags) func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		// Get plugin-dir from flags
		pluginDir, err := cmd.Flags().GetString("plugin-dir")
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}

		// Get skip-plugins from flags
		skipPlugins, err := cmd.Flags().GetStringSlice("skip-plugins")
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}

		// Get plugin names using shared function
		f.SetCmdName("transform")
		log, err := f.GetLoggerOrDefault()
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		pluginNames, err := listplugins.GetPluginNames(pluginDir, skipPlugins, log)
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}

		return pluginNames, cobra.ShellCompDirectiveNoFileComp
	}
}

func NewTransformCommand(streams genericclioptions.IOStreams, f *flags.GlobalFlags) *cobra.Command {
	o := &Options{
		cobraGlobalFlags: f,
		log:              logrus.StandardLogger(),
		IOStreams:        streams,
	}
	cmd := &cobra.Command{
		Use:   "transform [stage...]",
		Short: "Create the transformations for the exported resources and plugins and save the results in a transform directory",
		Long: `Transform exported Kubernetes resources through one or more stages.

Stages can be specified by:
- Stage directory name (e.g., 10_KubernetesPlugin)
- Plugin name (e.g., KubernetesPlugin)

If no stages specified, all discovered stages are run.`,
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: getPluginCompletions(f),
		RunE: func(c *cobra.Command, args []string) error {
			if err := o.Complete(c, args); err != nil {
				return err
			}
			if err := o.Validate(); err != nil {
				return err
			}
			c.SilenceUsage = true
			if err := o.Run(); err != nil {
				return err
			}

			return nil
		},
		PreRun: func(cmd *cobra.Command, args []string) {
			viper.BindPFlags(cmd.Flags())
			viper.BindPFlags(cmd.PersistentFlags())
			viper.Unmarshal(&o.Flags)
			viper.Unmarshal(&o.globalFlags)
		},
	}

	addFlagsForOptions(&o.cobraFlags, cmd)
	cmd.AddCommand(optionals.NewOptionalsCommand(f))
	cmd.AddCommand(listplugins.NewListPluginsCommand(f))
	return cmd
}

func addFlagsForOptions(o *Flags, cmd *cobra.Command) {
	home := os.Getenv("HOME")
	defaultPluginDir := home + plugin.DefaultLocalPluginDir
	cmd.Flags().StringVarP(&o.ExportDir, "export-dir", "e", "export", "The path where the kubernetes resources are saved")
	cmd.Flags().StringVarP(&o.TransformDir, "transform-dir", "t", "transform", "The path where files that contain the transformations are saved")
	cmd.Flags().StringVar(&o.InstructionsFile, "instructions-file", "", "Path to the transform instructions file")
	cmd.Flags().BoolVar(&o.Overwrite, "overwrite", false, "Overwrite existing stage directories even if they contain user modifications")

	cmd.Flags().StringVar(&o.OptionalFlags, "optional-flags", "", "JSON string holding flag value pairs to be passed to all plugins (e.g. '{\"registry-replacement\": \"docker.io=quay.io\"}')")
	cmd.Flags().StringArrayVar(&o.StageOptionals, "stage-optionals", nil, "Per-stage optional flags as StageName=JSON, repeatable (e.g. --stage-optionals 'KubernetesPlugin={\"registry-replacement\":\"docker.io=quay.io\"}')")

	// Kustomize arguments
	cmd.Flags().StringVar(&o.KustomizeArgs, "kustomize-args", "", "Additional arguments for kustomize (e.g., '--enable-helm --helm-command=helm3')")

	// These flags pass down to subcommands
	cmd.PersistentFlags().StringVarP(&o.PluginDir, "plugin-dir", "p", defaultPluginDir, "The path where binary plugins are located")
	cmd.PersistentFlags().StringSliceVarP(&o.SkipPlugins, "skip-plugins", "s", nil, "A comma-separated list of plugins to skip")

}

func (o *Options) run() error {
	log := o.log
	runStart := time.Now()

	log.Debugf("Starting transform...")
	exportDir, err := filepath.Abs(o.ExportDir)
	if err != nil {
		log.Errorf("Failed to resolve export directory path %q: %v", o.ExportDir, err)
		return err
	}

	pluginDir, err := filepath.Abs(o.PluginDir)
	if err != nil {
		log.Errorf("Failed to resolve plugin directory path %q: %v", o.PluginDir, err)
		return err
	}

	transformDir, err := filepath.Abs(o.TransformDir)
	if err != nil {
		log.Errorf("Failed to resolve transform directory path %q: %v", o.TransformDir, err)
		return err
	}

	if o.InstructionsFile != "" && len(o.RequestedStages) > 0 {
		log.Debugf("Cannot use --instructions-file together with positional stage arguments")
		return fmt.Errorf("use either --instructions-file or positional stage arguments, not both")
	}
	if o.InstructionsFile != "" && len(o.StageOptionals) > 0 {
		return fmt.Errorf("use either --instructions-file or --stage-optionals, not both")
	}

	var instructionStages []string
	var instructionPluginStages []string
	var instructionStageOptionals map[string]map[string]string
	if o.InstructionsFile != "" {
		instructionsFilePath, err := filepath.Abs(o.InstructionsFile)
		if err != nil {
			log.Debugf("Failed to resolve instructions file path %q: %v", o.InstructionsFile, err)
			return fmt.Errorf("failed to resolve instructions file path %q: %w", o.InstructionsFile, err)
		}
		cfg, err := internalTransform.LoadInstructions(instructionsFilePath)
		if err != nil {
			log.Errorf("Failed to load instructions file %q: %v", instructionsFilePath, err)
			return err
		}
		instructionPluginStages = cfg.StageNames()
		instructionStages = internalTransform.GenerateStageDirNames(instructionPluginStages)
		instructionStageOptionals, err = cfg.StageOptionals()
		if err != nil {
			return fmt.Errorf("invalid instructions file %q: %w", instructionsFilePath, err)
		}
	}
	// Parse optional flags
	var optionalFlags map[string]string
	if len(o.OptionalFlags) > 0 {
		err = json.Unmarshal([]byte(o.OptionalFlags), &optionalFlags)
		if err != nil {
			log.Errorf("Failed to parse optional-flags JSON: %v", err)
			return err
		}
		optionalFlags, err = optionalFlagsToLowerChecked(optionalFlags)
		if err != nil {
			return fmt.Errorf("invalid --optional-flags: %w", err)
		}
	}

	// Parse per-stage optional flags from CLI
	var stageOptionalFlags map[string]map[string]string
	if len(o.StageOptionals) > 0 {
		stageOptionalFlags, err = parseStageOptionals(o.StageOptionals)
		if err != nil {
			return err
		}
	}

	// Use instruction file per-stage optionals if present, otherwise CLI
	if instructionStageOptionals != nil {
		stageOptionalFlags = instructionStageOptionals
	}

	// Parse and validate kustomize arguments
	kustomizeArgs, err := kustomize.ParseAndValidateArgs(o.KustomizeArgs)
	if err != nil {
		log.Debugf("Invalid kustomize-args %q: %v", o.KustomizeArgs, err)
		return fmt.Errorf("invalid kustomize-args: %w", err)
	}

	// Pre-flight: load all plugins once (unfiltered), then derive skipped count
	// by matching names against the skip list — avoids a second discovery call and
	// prevents a negative count if the second call had failed.
	allPluginsTotal, err := plugin.GetFilteredPlugins(pluginDir, nil, log)
	if err != nil {
		log.Debugf("Failed to load plugins for banner: %v", err)
		return fmt.Errorf("failed to load plugins: %w", err)
	}
	skipSet := make(map[string]bool, len(o.SkipPlugins))
	for _, s := range o.SkipPlugins {
		skipSet[s] = true
	}
	actualSkipped := 0
	for _, p := range allPluginsTotal {
		if skipSet[p.Metadata().Name] {
			actualSkipped++
		}
	}
	loadedCount := len(allPluginsTotal) - actualSkipped

	// exportFiles is best-effort — a read error shows "unavailable" rather than a
	// misleading zero, since a later stage can still succeed using predecessor output.
	exportFiles, exportFilesErr := file.ReadFilesWithLogger(context.Background(), exportDir, log)
	var filesValue string
	if exportFilesErr != nil {
		filesValue = "unavailable"
	} else {
		filesValue = fmt.Sprintf("%d YAML documents to process", len(exportFiles))
	}

	cli.PrintBanner(o.ErrOut, "crane transform", []cli.OutputField{
		{Label: "export-dir", Value: exportDir},
		{Label: "transform-dir", Value: transformDir},
		{Label: "plugins", Value: fmt.Sprintf("%d loaded (%d skipped)", loadedCount, actualSkipped)},
		{Label: "files", Value: filesValue},
	})

	// Create orchestrator
	orchestrator := &internalTransform.Orchestrator{
		Log:                log.WithField("command", "transform").Logger,
		ExportDir:          exportDir,
		TransformDir:       transformDir,
		PluginDir:          pluginDir,
		SkipPlugins:        o.SkipPlugins,
		OptionalFlags:      optionalFlags,
		StageOptionalFlags: stageOptionalFlags,
		Overwrite:          o.Overwrite,
		CraneVersion:       "v1.0.0", // TODO: Get from build version
		NewlyCreatedStages: make(map[string]bool),
		KustomizeArgs:      kustomizeArgs,
	}

	// In-place progress: \r + ANSI erase-line so long filenames don't leave a tail.
	// Throttled to at most one render per 100ms; first and last resource always render.
	// The displayed stage and filename are truncated to the terminal width, preventing
	// an intermediate update from wrapping and becoming a permanent extra line.
	// lineOpen tracks whether a \r line without a trailing \n is pending, so that
	// any early-exit error path can flush it before writing diagnostics.
	var (
		lineOpen   bool
		lastRender time.Time
	)
	flushProgressLine := func() {
		if lineOpen {
			fmt.Fprintln(o.ErrOut)
			lineOpen = false
		}
	}
	defer flushProgressLine()

	orchestrator.FlushProgressFunc = flushProgressLine
	orchestrator.ProgressFunc = func(stageName string, processed, total int, filename string) {
		if total == 0 {
			return
		}
		isLast := processed == total
		if !isLast && processed != 1 && time.Since(lastRender) < 100*time.Millisecond {
			return
		}
		lastRender = time.Now()
		progress := formatProgressLine(stageName, processed, total, filename, progressLineWidth(o.ErrOut))
		if isLast {
			fmt.Fprintf(o.ErrOut, "\r\033[2K%s\n", progress)
			lineOpen = false
		} else {
			fmt.Fprintf(o.ErrOut, "\r\033[2K%s", progress)
			lineOpen = true
		}
	}

	var totalResult internalTransform.TransformResult

	// Determine which stages to run
	var selector internalTransform.StageSelector
	if len(instructionStages) > 0 {
		log.Debugf("Running stages from instructions file: %s", o.InstructionsFile)
		if err := o.reconcileInstructionStages(transformDir, instructionStages, log); err != nil {
			log.Errorf("Failed to reconcile instruction stages: %v", err)
			return err
		}
		for i, stageName := range instructionStages {
			stageDir := filepath.Join(transformDir, stageName)
			_, err := os.Stat(stageDir)
			stageExists := err == nil
			if err != nil && !os.IsNotExist(err) {
				log.Debugf("Failed to inspect stage directory %q: %v", stageDir, err)
				return fmt.Errorf("failed to inspect stage directory %s: %w", stageDir, err)
			}

			if !stageExists {
				log.Debugf("Creating stage directory: %s", stageName)
				if err := createStageDirectory(transformDir, stageName, orchestrator); err != nil {
					log.Errorf("Failed to create stage %q in %q: %v", stageName, transformDir, err)
					return err
				}
			}
			selector = internalTransform.StageSelector{
				Stages: []string{stageName},
			}
			log.Debugf("Running stage: %s", stageName)
			stageOrchestrator := *orchestrator
			stageOrchestrator.StageOptionalFlags = stageOptionalsForPlugin(instructionStageOptionals, instructionPluginStages[i])
			result, err := o.runStageWithCleanup(&stageOrchestrator, selector, stageDir, !stageExists, log)
			if err != nil {
				log.Errorf("Failed to run stage %q: %v", stageName, err)
				return err
			}
			totalResult.Add(result)
		}
		log.Debugf("Transform complete (instructions file stages)")
	} else if len(o.RequestedStages) > 0 {
		// User specified specific stages to run via positional arguments
		resolvedStages, prerequisiteResult, err := o.resolveAndValidateStages(o.RequestedStages, orchestrator, transformDir, pluginDir, log)
		if err != nil {
			log.Errorf("Failed to resolve and validate stages: %v", err)
			return err
		}
		totalResult.Add(prerequisiteResult)

		selector = internalTransform.StageSelector{
			Stages: resolvedStages,
		}
		log.Debugf("Running %d stage(s): %v", len(resolvedStages), resolvedStages)

		result, runErr := orchestrator.RunMultiStage(selector)
		if runErr != nil {
			log.Errorf("Transform failed: %v", runErr)
			return runErr
		}
		totalResult.Add(result)
		log.Debugf("Transform complete (%d requested stage(s))", len(resolvedStages))
	} else {
		// No stage parameters given - discover existing stages or create default
		existingStages, err := internalTransform.DiscoverStages(transformDir)
		if err != nil {
			log.Debugf("Failed to discover stages in %q: %v", transformDir, err)
			return fmt.Errorf("failed to discover stages: %w", err)
		}

		if len(existingStages) == 0 {
			// No stages exist - load all available plugins and create stages for each
			allPlugins, err := plugin.GetFilteredPlugins(pluginDir, o.SkipPlugins, log)
			if err != nil {
				log.Debugf("Failed to load plugins from %q: %v", pluginDir, err)
				return fmt.Errorf("failed to load plugins: %w", err)
			}

			if len(allPlugins) == 0 {
				log.Debugf("No plugins found in plugin directory %q", pluginDir)
				return fmt.Errorf("no plugins found in plugin directories")
			}

			log.Debugf("No existing stages found, creating default stages for %d plugin(s)", len(allPlugins))

			// Create stages for all plugins
			stageNames, err := o.createDefaultStagesForAllPlugins(orchestrator, transformDir, allPlugins, log)
			if err != nil {
				log.Debugf("Failed to create default stages: %v", err)
				return fmt.Errorf("failed to create default stages: %w", err)
			}

			log.Debugf("Created %d default stage(s): %v", len(stageNames), stageNames)

			// Empty selector = run all stages
			selector = internalTransform.StageSelector{}
			log.Debugf("Populating and executing all default stages")
		} else {
			// Run all discovered stages
			log.Debugf("Discovered %d existing stage(s), running all", len(existingStages))
			// Empty selector means run all stages
		}

		result, runErr := orchestrator.RunMultiStage(selector)
		if runErr != nil {
			log.Errorf("Transform failed: %v", runErr)
			return runErr
		}
		totalResult.Add(result)
		log.Debugf("Transform complete (all stages)")
	}

	duration := time.Since(runStart).Round(time.Second)
	ignoredPatchesReportPath, err := writeIgnoredPatchesReport(transformDir, totalResult.IgnoredPatches)
	if err != nil {
		return err
	}
	cli.PrintSummary(o.ErrOut, []cli.OutputField{
		{Label: "resources written (all stages)", Value: fmt.Sprintf("%d", totalResult.ResourcesWritten)},
		{Label: "patch files written", Value: fmt.Sprintf("%d", totalResult.PatchFilesWritten)},
		{Label: "whiteouts created", Value: fmt.Sprintf("%d", totalResult.WhiteoutsCreated)},
		{Label: "ignored patches", Value: fmt.Sprintf("%d (report: %s)", len(totalResult.IgnoredPatches), ignoredPatchesReportPath)},
		{Label: "duration", Value: duration.String()},
	}, true)

	return nil
}

// writeIgnoredPatchesReport writes the ignored operations observed in this run.
// It always writes the report, including for zero ignored patches, so the summary
// points to a deterministic and current location.
func writeIgnoredPatchesReport(transformDir string, ignoredPatches []internalTransform.IgnoredPatch) (string, error) {
	reportPath := filepath.Join(transformDir, "ignored-patches-report.yaml")
	report, err := yaml.Marshal(struct {
		IgnoredPatches []internalTransform.IgnoredPatch `json:"ignoredPatches" yaml:"ignoredPatches"`
	}{IgnoredPatches: ignoredPatches})
	if err != nil {
		return "", fmt.Errorf("failed to serialize ignored patches report: %w", err)
	}
	if err := os.WriteFile(reportPath, report, 0644); err != nil {
		return "", fmt.Errorf("failed to write ignored patches report %s: %w", reportPath, err)
	}
	return reportPath, nil
}

// stageOptionalsForPlugin restricts instruction optionals to the plugin being
// run because instructions stages are executed individually.
func stageOptionalsForPlugin(optionals map[string]map[string]string, pluginName string) map[string]map[string]string {
	flags, ok := optionals[pluginName]
	if !ok {
		return nil
	}
	return map[string]map[string]string{pluginName: flags}
}

// parseStageOptionals parses --stage-optionals values from "StageName=JSON" format
// into a map of stage name to optional flags.
func parseStageOptionals(values []string) (map[string]map[string]string, error) {
	result := make(map[string]map[string]string, len(values))
	for _, v := range values {
		stageName, jsonStr, found := strings.Cut(v, "=")
		if !found {
			return nil, fmt.Errorf("invalid --stage-optionals value %q: expected format StageName=JSON", v)
		}

		if stageName == "" {
			return nil, fmt.Errorf("invalid --stage-optionals value %q: stage name is empty", v)
		}
		if _, exists := result[stageName]; exists {
			return nil, fmt.Errorf("duplicate --stage-optionals for stage %q", stageName)
		}

		var flags map[string]string
		if err := json.Unmarshal([]byte(jsonStr), &flags); err != nil {
			return nil, fmt.Errorf("invalid JSON in --stage-optionals for stage %q: %w", stageName, err)
		}
		if flags == nil {
			return nil, fmt.Errorf("invalid JSON in --stage-optionals for stage %q: expected a JSON object, got null", stageName)
		}
		lower, err := optionalFlagsToLowerChecked(flags)
		if err != nil {
			return nil, fmt.Errorf("invalid --stage-optionals for stage %q: %w", stageName, err)
		}
		result[stageName] = lower
	}
	return result, nil
}

// Returns an extras map with lowercased keys, since any keys coming from the config file
// are lower-cased by viper
func optionalFlagsToLowerChecked(inFlags map[string]string) (map[string]string, error) {
	lowerMap := make(map[string]string, len(inFlags))
	for key, val := range inFlags {
		lk := strings.ToLower(key)
		if _, exists := lowerMap[lk]; exists {
			return nil, fmt.Errorf("duplicate optional key %q (case-insensitive collision)", lk)
		}
		lowerMap[lk] = val
	}
	return lowerMap, nil
}

// runStageWithCleanup runs a single stage and optionally cleans up on error.
// This is used by the instructions file code path which runs stages one at a time.
func (o *Options) runStageWithCleanup(orchestrator *internalTransform.Orchestrator, selector internalTransform.StageSelector, stageDir string, cleanupOnError bool, log *logrus.Logger) (internalTransform.TransformResult, error) {
	result, err := orchestrator.RunMultiStage(selector)
	if err != nil && cleanupOnError {
		log.Warnf("Stage execution failed, cleaning up stage directory %q: %v", stageDir, err)
		if removeErr := os.RemoveAll(stageDir); removeErr != nil {
			log.Errorf("Failed to clean up stage directory %s: %v", stageDir, removeErr)
		}
	}
	return result, err
}

// reconcileInstructionStages compares discovered stage directories in transform/
// against the desired stage names generated from --instructions-file.
// Without --overwrite, it fails if extra stage directories are found.
// With --overwrite, it deletes those extra stage directories so transform/
// matches the instructions-defined stage set.
func (o *Options) reconcileInstructionStages(transformDir string, desiredStages []string, log *logrus.Logger) error {
	existingStages, err := internalTransform.DiscoverStages(transformDir)
	if err != nil {
		log.Debugf("Failed to discover existing stages in %q for instructions reconciliation: %v", transformDir, err)
		return fmt.Errorf("failed to discover existing stages for instructions reconciliation: %w", err)
	}

	desiredSet := make(map[string]struct{}, len(desiredStages))
	for _, stage := range desiredStages {
		desiredSet[stage] = struct{}{}
	}

	var extras []string
	for _, stage := range existingStages {
		if _, exists := desiredSet[stage.DirName]; !exists {
			extras = append(extras, stage.DirName)
		}
	}

	if len(extras) == 0 {
		return nil
	}

	sort.Strings(extras)

	if !o.Overwrite {
		log.Debugf("Extra stage directories found that do not match --instructions-file: %s", strings.Join(extras, ", "))
		return fmt.Errorf(
			"stages in transform/ do not match --instructions-file: extra stage directories: %s. Re-run with --overwrite to reconcile",
			strings.Join(extras, ", "),
		)
	}

	for _, extra := range extras {
		stagePath := filepath.Join(transformDir, extra) // transform/<stageName>
		if err := os.RemoveAll(stagePath); err != nil {
			log.Debugf("Failed to delete extra stage directory %q: %v", stagePath, err)
			return fmt.Errorf("failed to delete extra stage directory %q at path %q: %w", extra, stagePath, err)
		}
		log.Infof("Deleted stage directory not present in instructions file: %s", stagePath)
	}
	return nil
}

// ensurePreviousStagesRun ensures all existing stages have been run
// and have output directories. This prepares the environment for creating a new stage.
func (o *Options) ensurePreviousStagesRun(orchestrator *internalTransform.Orchestrator, transformDir string, log *logrus.Logger) (internalTransform.TransformResult, error) {
	existingStages, err := internalTransform.DiscoverStages(transformDir)
	if err != nil {
		log.Debugf("Failed to discover existing stages in %q: %v", transformDir, err)
		return internalTransform.TransformResult{}, fmt.Errorf("failed to discover existing stages: %w", err)
	}
	return o.ensureStagesHaveOutput(orchestrator, existingStages, transformDir, log)
}

// ensureStagesHaveOutput recursively ensures all stages in the list have been executed
// and have output directories. Stages are processed in order from first to last.
func (o *Options) ensureStagesHaveOutput(orchestrator *internalTransform.Orchestrator, stages []internalTransform.Stage, transformDir string, log *logrus.Logger) (internalTransform.TransformResult, error) {
	var result internalTransform.TransformResult
	opts := file.PathOpts{
		TransformDir: transformDir,
	}

	for _, stage := range stages {
		// Skip stages that are being created in this same invocation
		// They don't need to have output yet
		if orchestrator.NewlyCreatedStages[stage.DirName] {
			log.Debugf("Stage %s is newly created in this invocation, skipping output check", stage.DirName)
			continue
		}

		stageOutputDir := opts.GetStageOutputDir(stage.DirName)

		if _, err := os.Stat(stageOutputDir); os.IsNotExist(err) {
			log.Infof("Stage %s hasn't been run yet, running it...", stage.DirName)

			selector := internalTransform.StageSelector{Stages: []string{stage.DirName}}
			stageResult, err := orchestrator.RunMultiStage(selector)
			result.Add(stageResult)
			if err != nil {
				log.Debugf("Failed to run stage %q: %v", stage.DirName, err)
				return result, fmt.Errorf("failed to run stage %s: %w", stage.DirName, err)
			}

			log.Infof("Stage %s completed successfully", stage.DirName)
		} else {
			log.Debugf("Stage %s already has output, skipping", stage.DirName)
		}
	}

	return result, nil
}

// createDefaultStagesForAllPlugins creates stage directories for all available plugins
// Returns list of stage names in priority order
func (o *Options) createDefaultStagesForAllPlugins(
	orchestrator *internalTransform.Orchestrator,
	transformDir string,
	allPlugins []cranelib.Plugin,
	log *logrus.Logger,
) ([]string, error) {
	var stageNames []string

	// Sort plugins by name for deterministic ordering
	sort.Slice(allPlugins, func(i, j int) bool {
		return allPlugins[i].Metadata().Name < allPlugins[j].Metadata().Name
	})

	// Assign priority to each plugin
	// Start at 10, increment by 5 for each plugin
	priority := 10

	for _, plugin := range allPlugins {
		pluginName := plugin.Metadata().Name

		// Validate plugin name is safe to use as directory name
		if err := validateStageNameToken(pluginName); err != nil {
			log.Warnf("Skipping plugin %q: %v", pluginName, err)
			continue
		}

		// Require "Plugin" suffix
		if !strings.HasSuffix(pluginName, "Plugin") {
			log.Warnf("Skipping plugin %q: name must end with 'Plugin'", pluginName)
			continue
		}

		// Use exact plugin metadata name in stage directory
		stageName := internalTransform.GenerateStageName(priority, pluginName)

		log.Debugf("Creating default stage for plugin: %s -> %s", pluginName, stageName)

		if err := createStageDirectory(transformDir, stageName, orchestrator); err != nil {
			log.Errorf("Failed to create default stage directory %q for plugin %q: %v", stageName, pluginName, err)
			return nil, err
		}

		stageNames = append(stageNames, stageName)
		priority += 5
	}

	return stageNames, nil
}

// validateStageNameToken validates that a name token is safe to use as a stage directory component
// Used for both plugin names and custom stage base names
// Returns error if the name is empty or contains unsafe characters
// Safe characters: A-Z, a-z, 0-9, hyphen, underscore
func validateStageNameToken(nameToken string) error {
	if nameToken == "" {
		return fmt.Errorf("name is empty")
	}

	// Verify name only contains safe characters: alphanumeric, hyphen, underscore
	// This automatically rejects: /, \, .., ., and any special characters
	if !safePluginNameRE.MatchString(nameToken) {
		return fmt.Errorf("contains unsafe characters (only A-Z, a-z, 0-9, -, _ allowed)")
	}

	return nil
}

// findStageByDirName searches for a stage by directory name
func findStageByDirName(existingStages []internalTransform.Stage, name string) (internalTransform.Stage, bool) {
	for _, stage := range existingStages {
		if stage.DirName == name {
			return stage, true
		}
	}
	return internalTransform.Stage{}, false
}

// findStagesByName returns all stages matching a plugin name or base name (without numeric prefix)
// For example, "CustomStage" would match both "20_CustomStage" and "50_CustomStage"
// "KubernetesPlugin" would match "10_KubernetesPlugin"
func findStagesByName(existingStages []internalTransform.Stage, name string) []internalTransform.Stage {
	var matches []internalTransform.Stage
	for _, stage := range existingStages {
		if stage.PluginName == name {
			matches = append(matches, stage)
		}
	}
	return matches
}

// createStageDirectory creates a stage directory with path traversal protection
// and marks it as newly created in the orchestrator
func createStageDirectory(transformDir, stageName string, orchestrator *internalTransform.Orchestrator) error {
	// Path traversal protection
	stageDir := filepath.Clean(filepath.Join(transformDir, stageName))
	cleanedTransformDir := filepath.Clean(transformDir)

	rel, err := filepath.Rel(cleanedTransformDir, stageDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("invalid stage path for %q: %q", stageName, stageName)
	}

	if err := os.MkdirAll(stageDir, 0700); err != nil {
		return fmt.Errorf("failed to create stage directory %s: %w", stageName, err)
	}

	// Mark as newly created
	orchestrator.NewlyCreatedStages[stageName] = true

	return nil
}

// createCustomStageWithExplicitName creates a custom stage with explicit priority (e.g., "50_CustomEdits")
func (o *Options) createCustomStageWithExplicitName(
	stageName string,
	orchestrator *internalTransform.Orchestrator,
	transformDir string,
	log *logrus.Logger,
) (internalTransform.TransformResult, error) {
	log.Infof("Creating custom stage directory %q with no plugins — resources will be copied as-is. If this was a typo, delete the directory and re-run with the correct stage name.", stageName)

	result, err := o.ensurePreviousStagesRun(orchestrator, transformDir, log)
	if err != nil {
		return result, fmt.Errorf("failed to ensure previous stages are run: %w", err)
	}

	if err := createStageDirectory(transformDir, stageName, orchestrator); err != nil {
		return result, err
	}
	return result, nil
}

// createCustomStageWithAutoPriority creates a custom stage with automatic priority
func (o *Options) createCustomStageWithAutoPriority(
	baseName string,
	priority int,
	orchestrator *internalTransform.Orchestrator,
	transformDir string,
	log *logrus.Logger,
) (string, internalTransform.TransformResult, error) {
	stageName := internalTransform.GenerateStageName(priority, baseName)
	log.Infof("Creating custom stage %q with no plugins — resources will be copied as-is. If this was a typo, delete the directory and re-run with the correct stage name.", stageName)

	result, err := o.ensurePreviousStagesRun(orchestrator, transformDir, log)
	if err != nil {
		return "", result, fmt.Errorf("failed to ensure previous stages are run: %w", err)
	}

	if err := createStageDirectory(transformDir, stageName, orchestrator); err != nil {
		log.Errorf("Failed to create stage directory %q: %v", stageName, err)
		return "", result, err
	}

	log.Debugf("Custom stage %q created successfully", stageName)
	return stageName, result, nil
}

// createPluginStage creates a stage for a plugin
func (o *Options) createPluginStage(
	pluginName string,
	priority int,
	orchestrator *internalTransform.Orchestrator,
	transformDir string,
	log *logrus.Logger,
) (string, internalTransform.TransformResult, error) {
	// Validate plugin name
	if err := validateStageNameToken(pluginName); err != nil {
		log.Errorf("Invalid plugin name %q: %v", pluginName, err)
		return "", internalTransform.TransformResult{}, fmt.Errorf("invalid plugin name %q: %w", pluginName, err)
	}

	// Require Plugin suffix
	if !strings.HasSuffix(pluginName, "Plugin") {
		log.Errorf("Plugin name %q must end with 'Plugin'", pluginName)
		return "", internalTransform.TransformResult{}, fmt.Errorf("plugin %q name must end with 'Plugin'", pluginName)
	}

	stageName := internalTransform.GenerateStageName(priority, pluginName)
	log.Infof("Creating stage for plugin %s -> %s", pluginName, stageName)

	result, err := o.ensurePreviousStagesRun(orchestrator, transformDir, log)
	if err != nil {
		return "", result, fmt.Errorf("failed to ensure previous stages are run: %w", err)
	}

	if err := createStageDirectory(transformDir, stageName, orchestrator); err != nil {
		return "", result, err
	}

	log.Debugf("Stage %q created successfully for plugin %q", stageName, pluginName)
	return stageName, result, nil
}

// resolveAndValidateStages resolves plugin names to stage directory names,
// validates stages exist or can be created, and handles mixed input
func (o *Options) resolveAndValidateStages(
	requestedStages []string,
	orchestrator *internalTransform.Orchestrator,
	transformDir string,
	pluginDir string,
	log *logrus.Logger,
) ([]string, internalTransform.TransformResult, error) {
	log.Debugf("Resolving %d requested stage(s): %v", len(requestedStages), requestedStages)

	// Discover existing stages
	existingStages, err := internalTransform.DiscoverStages(transformDir)
	if err != nil {
		log.Errorf("Failed to discover stages in %q: %v", transformDir, err)
		return nil, internalTransform.TransformResult{}, fmt.Errorf("failed to discover stages: %w", err)
	}

	// Compute next available priority once before the loop
	// This ensures each newly created stage gets a unique, increasing priority
	maxPriority := 0
	for _, stage := range existingStages {
		if stage.Priority > maxPriority {
			maxPriority = stage.Priority
		}
	}
	nextPriority := maxPriority + 10

	var resolved []string
	var prerequisiteResult internalTransform.TransformResult
	seen := make(map[string]bool)    // Prevent duplicates
	var allPlugins []cranelib.Plugin // Lazy-loaded on first plugin creation

	for _, requested := range requestedStages {
		if seen[requested] {
			log.Debugf("Skipping duplicate stage request %q", requested)
			continue
		}

		// Try exact stage directory name match
		if stage, found := findStageByDirName(existingStages, requested); found {
			log.Debugf("Found stage by exact directory name %q", requested)
			resolved = append(resolved, stage.DirName)
			seen[stage.DirName] = true
			continue
		}

		isPluginName := strings.HasSuffix(requested, "Plugin")

		if isPluginName {
			matchingStages := findStagesByName(existingStages, requested)

			if len(matchingStages) > 1 {
				stageNames := make([]string, len(matchingStages))
				for i, s := range matchingStages {
					stageNames[i] = s.DirName
				}
				log.Errorf("Plugin %q found in multiple stages: %v", requested, stageNames)
				return nil, prerequisiteResult, fmt.Errorf(
					"plugin %q found in multiple stages: %v. Please specify exact stage directory name",
					requested, stageNames)
			}

			if len(matchingStages) == 1 {
				stageName := matchingStages[0].DirName
				if !seen[stageName] {
					log.Infof("Found existing stage for plugin %s: %s", requested, stageName)
					resolved = append(resolved, stageName)
					seen[stageName] = true
				}
				continue
			}
		}

		log.Infof("Stage for %q not found, attempting to create", requested)

		// Try creating explicit custom stage (e.g., "50_CustomEdits")
		if err := internalTransform.ValidateStageName(requested); err == nil {
			result, err := o.createCustomStageWithExplicitName(requested, orchestrator, transformDir, log)
			prerequisiteResult.Add(result)
			if err != nil {
				return nil, prerequisiteResult, err
			}
			resolved = append(resolved, requested)
			seen[requested] = true
			continue
		}

		// For custom base names, check existing or create with auto-priority
		if !isPluginName {
			matchingBaseStages := findStagesByName(existingStages, requested)

			if len(matchingBaseStages) > 1 {
				stageNames := make([]string, len(matchingBaseStages))
				for i, s := range matchingBaseStages {
					stageNames[i] = s.DirName
				}
				log.Errorf("Custom stage base name %q found in multiple stages: %v", requested, stageNames)
				return nil, prerequisiteResult, fmt.Errorf(
					"custom stage base name %q found in multiple stages: %v. Please specify exact stage directory name",
					requested, stageNames)
			}

			if len(matchingBaseStages) == 1 {
				existingStage := matchingBaseStages[0]
				log.Infof("Found existing stage for base name %q: %s", requested, existingStage.DirName)
				resolved = append(resolved, existingStage.DirName)
				seen[existingStage.DirName] = true
				continue
			}

			if validationErr := validateStageNameToken(requested); validationErr != nil {
				log.Errorf("Invalid custom stage name %q: %v", requested, validationErr)
				return nil, prerequisiteResult, fmt.Errorf("invalid custom stage name %q: %w", requested, validationErr)
			}

			stageName, result, err := o.createCustomStageWithAutoPriority(requested, nextPriority, orchestrator, transformDir, log)
			prerequisiteResult.Add(result)
			if err != nil {
				return nil, prerequisiteResult, err
			}
			resolved = append(resolved, stageName)
			seen[stageName] = true
			nextPriority += 10
			continue
		}

		// Plugin name - lazy-load and create stage
		if allPlugins == nil {
			allPlugins, err = plugin.GetFilteredPlugins(pluginDir, o.SkipPlugins, log)
			if err != nil {
				log.Errorf("Failed to load plugins from %q: %v", pluginDir, err)
				return nil, prerequisiteResult, fmt.Errorf("failed to load plugins: %w", err)
			}
		}

		var matchedPlugin cranelib.Plugin
		for _, p := range allPlugins {
			if p.Metadata().Name == requested {
				matchedPlugin = p
				break
			}
		}

		if matchedPlugin == nil {
			log.Errorf("Plugin %q not found in %q", requested, pluginDir)
			return nil, prerequisiteResult, fmt.Errorf("plugin %q not found", requested)
		}

		stageName, result, err := o.createPluginStage(matchedPlugin.Metadata().Name, nextPriority, orchestrator, transformDir, log)
		prerequisiteResult.Add(result)
		if err != nil {
			return nil, prerequisiteResult, err
		}

		resolved = append(resolved, stageName)
		seen[stageName] = true
		nextPriority += 10
	}

	if len(resolved) == 0 {
		log.Errorf("No valid stages found or could be created from: %v", requestedStages)
		return nil, prerequisiteResult, fmt.Errorf("no valid stages found or could be created")
	}

	log.Debugf("Resolved %d stage(s): %v", len(resolved), resolved)
	return resolved, prerequisiteResult, nil
}
