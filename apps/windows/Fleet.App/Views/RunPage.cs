// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>A command of one's own on several servers. Equal answers are one line, so that one only reads what differs.</summary>
public sealed partial class RunPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Runner runner;
    private readonly Sheet sheet = new() { Called = "Answers" };
    private readonly ContentControl above = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly FreePane pane;
    private readonly ServerPicker picker = new();
    private readonly TextBox line = new() { AcceptsReturn = false, TextWrapping = TextWrapping.Wrap, MinHeight = 76, IsSpellCheckEnabled = false, PlaceholderText = "uname -r", FontFamily = (FontFamily)Application.Current.Resources["Mono"], FontSize = 12.5 };
    private readonly Button run, stop;
    private readonly StackPanel form;
    private string shown = "";

    public RunPage()
    {
        runner = main.Model.Runner;
        pane = new(ShowDetails);
        AutomationProperties.SetName(line, "Command");
        line.TextChanged += (_, _) => { runner.Command = line.Text; Enable(); };
        line.PreviewKeyDown += (_, args) => { if (args.Key == VirtualKey.Enter) { args.Handled = true; if (run!.IsEnabled && runner.Phase != Phase.Running) Run(); } };
        picker.Chosen += names => { runner.Aim(names); Enable(); };
        (run, stop) = (Pane.Act("Run", null, Run, "AccentButton"), Pane.Act("Stop", null, runner.Stop));
        form = new StackPanel { Margin = new Thickness(0, 0, 0, 20), Children = { Pane.Field("Command", line), Pane.Field("Where", picker, above: 14), new StackPanel { Margin = new Thickness(0, 16, 0, 0), Children = { run, stop } } } };
        sheet.Columns = new(new("answer", "Answer", 200, 1, sorts: false), new("servers", "Servers", 170, 0.5, sorts: false), new("state", "State", 90, right: true, sorts: false));
        sheet.Above = above;
        sheet.Empty = Bars.Beginning("One command, many servers", "Equal answers are put together, so that you only read what differs");
        sheet.Picks += pane.Show;
        Content = sheet;
    }

    public FrameworkElement Details => pane;
    public bool Needs => true;
    public bool Land() => line.Focus(FocusState.Programmatic);

    public void Come(object? what, bool isNew)
    {
        runner.PropertyChanged += Changed;
        if (runner.Targets.Count == 0) runner.Aim(main.Model.Servers.Where(s => s.Health != Health.Offline).Select(s => s.Name));
        picker.Now = runner.Targets;
        line.Text = runner.Command;
        Show();
    }

    public void Leave() => runner.PropertyChanged -= Changed;
    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        // Whatever is typed or chosen here is there already.
        if (args.PropertyName is nameof(Runner.Command)) return;
        picker.Now = runner.Targets;
        if (args.PropertyName is nameof(Runner.Targets)) { Enable(); return; }
        if (line.Text != runner.Command) line.Text = runner.Command;
        Show();
    }

    private void Enable() => run.IsEnabled = line.Text.Trim().Length > 0 && runner.Targets.Count > 0;

    private void Show()
    {
        var going = runner.Phase == Phase.Running;
        (run.Visibility, stop.Visibility) = going ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        Enable();
        var now = runner.Phase == Phase.Idle ? "" : runner.Title + "|" + runner.Subtitle;
        if (now != shown || now.Length == 0) (shown, above.Content) = (now, now.Length == 0 ? null : Bars.Head(runner.Title, runner.Subtitle));
        var common = Wording.Common(runner.Answers);
        sheet.Show(
        [
            .. runner.Answers.Select((a, i) => Row(a, i, common is not null && a != common)),
            .. runner.Pending.Count > 0 ? new[] { new SheetRow("pending", string.Join(',', runner.Pending), $"Waiting for {runner.Pending.Count}", () => [Cell.Named(new StatusSign { State = JobState.Running }, "Waiting"), Cell.Text(string.Join(", ", runner.Pending)), Cell.Text("")]) } : [],
        ]);
        pane.Show();
    }

    private static string State(Answer answer) => answer.Status switch { "ok" => "OK", "failed" => $"Code {answer.ExitCode}", "timeout" => "Too slow", "blocked" => "Not allowed", "staged" => "Waits", "error" => "No answer", "cancelled" => "Stopped", var other => other };

    private static SheetRow Row(Answer answer, int at, bool isOdd)
    {
        var (names, first) = (string.Join(", ", answer.Servers), answer.Output.Split('\n').FirstOrDefault(l => l.Trim().Length > 0) ?? "(no output)");
        var bad = answer.Status is "failed" or "error" or "timeout";
        return new($"{at}", $"{names} {answer.Status} {first} {isOdd}", $"{first}: {names}, {State(answer)}", () => [Cell.Named(bad ? new StatusSign { Health = Health.Offline } : answer.Status == "ok" ? new StatusSign { State = JobState.Done } : new StatusSign { Health = Health.Pending }, first, code: true), Cell.Text(names), Cell.Text(State(answer), bad ? "InkRed" : "InkText2", right: true)]);
    }

    private void ShowDetails()
    {
        var answer = int.TryParse(sheet.Picked, out var at) && at < runner.Answers.Count ? runner.Answers[at] : null;
        pane.Say("run", $"{sheet.Picked} {answer?.Output} {answer?.Servers.Count}", () =>
        [
            form,
            answer is null ? null : Pane.Part(answer.Servers.Count == 1 ? "Server" : "Servers", answer.Servers.Take(12).Select(name => Pane.Line(name, "", main.Model.Server(name)?.Group ?? "", go: () => main.Open(name)))),
            answer is null ? null : Pane.Part("Answer", answer.Output.Length > 0 ? Pane.Code(answer.Output) : Pane.Words("It has printed nothing"), Pane.Line("Exit code", "", $"{answer.ExitCode}")),
        ]);
    }

    private void Run() => runner.Run(why => main.Confirm("Run this command?", why, "Run it"));
}
