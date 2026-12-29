// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Text.Json.Nodes;
using Fleet.App.Controls;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Automation.Peers;

namespace Fleet.App.Views;

/// <summary>Something to fill in for every kind of value a playbook has, so that nobody has to know how it is written down.</summary>
internal static class Fields
{
    /// <summary>More choices than this are a list that opens.</summary>
    private const int MostSideBySide = 3;

    public static string Capital(string text) => text.Length > 0 ? char.ToUpperInvariant(text[0]) + text[1..] : text;

    public static TextBox Text(string now, Action<string> set, string name, string hint = "", bool isCode = false, bool isLong = false)
    {
        var box = new TextBox { Text = now.ReplaceLineEndings("\r"), PlaceholderText = hint, IsSpellCheckEnabled = !isCode && isLong, AcceptsReturn = isLong, TextWrapping = isLong ? TextWrapping.Wrap : TextWrapping.NoWrap };
        if (isLong) (box.MinHeight, box.MaxHeight) = (76, 300);
        if (isCode) (box.FontFamily, box.FontSize) = ((Microsoft.UI.Xaml.Media.FontFamily)Application.Current.Resources["Mono"], 12.5);
        // The font of code sits higher in its line.
        if (isCode && !isLong) box.Padding = new Thickness(9, 6, 9, 3);
        // A hint in words is not to be taken for something that was typed.
        if (isCode && !isLong && hint.Contains(' '))
        {
            var (code, usual, inside) = (box.FontFamily, Microsoft.UI.Xaml.Media.FontFamily.XamlAutoFontFamily, box.Padding);
            void Dress()
            {
                if (box.Text.Length > 0) (box.FontFamily, box.FontSize, box.Padding) = (code, 12.5, inside);
                else { box.FontFamily = usual; box.ClearValue(Control.FontSizeProperty); box.ClearValue(Control.PaddingProperty); }
            }
            Dress();
            box.TextChanged += (_, _) => Dress();
        }
        AutomationProperties.SetName(box, name);
        box.TextChanged += (_, _) => set(box.Text.ReplaceLineEndings("\n"));
        return box;
    }

    /// <summary>A few choices stand side by side, more of them in a list that opens.</summary>
    public static FrameworkElement Choice(IReadOnlyList<OfferChoice> choices, string now, Action<string> set, string name)
    {
        if (choices.Count > MostSideBySide || choices.Sum(c => c.Title.Length) > 34)
        {
            return List(choices, now, set, name);
        }
        return Switch(choices, now, set, name);
    }

    /// <summary>A list that opens.</summary>
    public static ComboBox List(IReadOnlyList<OfferChoice> choices, string now, Action<string> set, string name)
    {
        var list = new ComboBox { PlaceholderText = "Choose", MinWidth = 160 };
        foreach (var choice in choices) list.Items.Add(new ComboBoxItem { Content = choice.Title, Tag = choice.Id });
        list.SelectedItem = list.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == now);
        // What is chosen may replace the list itself, so it has to be shut by then.
        var picked = false;
        void Tell() { picked = false; if (list.SelectedItem is ComboBoxItem { Tag: string id }) set(id); }
        list.SelectionChanged += (_, _) => { if (list.IsDropDownOpen) picked = true; else Tell(); };
        list.DropDownClosed += (_, _) => { if (picked) Tell(); };
        AutomationProperties.SetName(list, name);
        return list;
    }

    /// <summary>A few choices side by side.</summary>
    public static SelectorBar Switch(IReadOnlyList<OfferChoice> choices, string now, Action<string> set, string name)
    {
        // The bar tells late about its first choice, which must not undo a newer one.
        var known = now;
        var bar = new SelectorBar { HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Center };
        foreach (var choice in choices) bar.Items.Add(new SelectorBarItem { Text = choice.Title, Tag = choice.Id, IsSelected = choice.Id == now });
        AutomationProperties.SetName(bar, name);
        bar.SelectionChanged += (_, _) => { if (bar.SelectedItem is { Tag: string id } && id != known) set(known = id); };
        return bar;
    }

    public static StackPanel Toggle(bool now, Action<bool> set, string title, string? about)
    {
        var toggle = new ToggleSwitch { IsOn = now, OnContent = "", OffContent = "", MinWidth = 0, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetName(toggle, title);
        toggle.Toggled += (_, _) => set(toggle.IsOn);
        var words = new TextBlock { Text = title, Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center };
        if (!string.IsNullOrEmpty(about)) ToolTipService.SetToolTip(words, about);
        return new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { toggle, words } };
    }

    public static NumberBox Number(double? now, Action<int?> set, string name, int least = 0, int most = 1_000_000)
    {
        var box = new NumberBox { Value = now ?? double.NaN, Minimum = least, Maximum = most, SpinButtonPlacementMode = NumberBoxSpinButtonPlacementMode.Compact, HorizontalAlignment = HorizontalAlignment.Left, MinWidth = 120 };
        AutomationProperties.SetName(box, name);
        box.ValueChanged += (_, _) => set(double.IsNaN(box.Value) ? null : (int)Math.Round(box.Value));
        return box;
    }

    /// <summary>A number and its unit; written down as "5m".</summary>
    public static StackPanel Duration(string now, Action<string> set, string name)
    {
        var (number, unit) = Spans.Read(now) is { } span ? Spans.Split(span) : (0, 'm');
        var units = new ComboBox { MinWidth = 110 };
        foreach (var (id, words) in new[] { ('s', "seconds"), ('m', "minutes"), ('h', "hours") }) units.Items.Add(new ComboBoxItem { Content = words, Tag = id, IsSelected = id == unit });
        AutomationProperties.SetName(units, $"{name}, unit");
        int? count = number > 0 ? number : null;
        void Tell() => set(count is > 0 && units.SelectedItem is ComboBoxItem { Tag: char id } ? count.Value.ToString(CultureInfo.InvariantCulture) + id : "");
        var box = Number(count, value => { count = value; Tell(); }, name);
        units.SelectionChanged += (_, _) => Tell();
        return new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { box, units } };
    }

    /// <summary>Several of what there is. What was chosen once and is gone stays visible, or nobody could take it away.</summary>
    public static StackPanel Several(IReadOnlyList<OfferChoice> choices, IReadOnlyList<string> now, Action<IReadOnlyList<string>> set, string empty)
    {
        var panel = new StackPanel { Spacing = 2 };
        var chosen = now.ToList();
        foreach (var choice in choices.Concat(now.Where(n => !choices.Any(c => c.Id == n)).Select(n => new OfferChoice { Id = n, Title = $"{n} (not there)" })))
        {
            var box = new CheckBox { Content = choice.Title, IsChecked = chosen.Contains(choice.Id), MinHeight = 30 };
            box.Click += (_, _) =>
            {
                if (box.IsChecked == true) chosen.Add(choice.Id); else chosen.Remove(choice.Id);
                set([.. chosen]);
            };
            panel.Children.Add(box);
        }
        if (panel.Children.Count == 0) panel.Children.Add(new TextBlock { Text = empty, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None });
        return panel;
    }

    /// <summary>The right thing to fill in for a field of the catalog. Earlier are the steps it can wait for.</summary>
    public static FrameworkElement For(StepField field, JsonNode? now, Action<JsonNode?> set, IReadOnlyList<string> earlier, Func<Task<string?>> bring)
    {
        var text = now.Text();
        void Words(string value) => set(JsonValue.Create(value));
        switch (field.Kind)
        {
            case "choice": return Choice(field.Choices, text, Words, field.Title);
            case "toggle": return Toggle(now.Flag(), on => set(JsonValue.Create(on)), field.Title, field.About);
            case "number": return Number(double.TryParse(text, NumberStyles.Float, CultureInfo.InvariantCulture, out var number) ? number : null, value => set(value is null ? null : JsonValue.Create(value.Value)), field.Title);
            case "duration": return Duration(text, Words, field.Title);
            case "long": return Text(text, Words, field.Title, isLong: true, isCode: true);
            case "command": return Text(text, Words, field.Title, isLong: true, isCode: true);
            case "list" when field.Choices.Count > 0: return Several(field.Choices, now.List(), some => set(some.ToJson()), "");
            case "list": return Text(string.Join(", ", now.List()), value => set(value.Split([',', ' '], StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries).ToJson()), field.Title, "nginx, curl");
            case "steps": return Several([.. earlier.Distinct().Select(name => new OfferChoice { Id = name, Title = name })], now.List(), some => set(some.ToJson()), "There is no step before this one yet.");
            case "retry":
                var retry = now as JsonObject ?? [];
                string times = retry.Text("times"), wait = retry.Text("wait");
                void Tell()
                {
                    if (times.Length == 0) { set(null); return; }
                    JsonObject value = new() { ["times"] = int.Parse(times, CultureInfo.InvariantCulture) };
                    if (wait.Length > 0) value["wait"] = wait;
                    set(value);
                }
                return new StackPanel
                {
                    Spacing = 10,
                    Children =
                    {
                        Labelled("How many times", Number(int.TryParse(times, out var count) ? count : null, value => { times = value?.ToString(CultureInfo.InvariantCulture) ?? ""; Tell(); }, "How many times", 1, 100)),
                        Labelled("With a pause of", Duration(wait, value => { wait = value; Tell(); }, "Pause between")),
                    },
                };
            case "file":
                var name = new TextBlock { Text = text.Length > 0 ? text : "No file yet", Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center };
                var choose = new Button { Content = "Choose a file", Style = Paint.Style("SoftButton") };
                choose.Click += async (_, _) => { if (await bring() is { } from) { name.Text = from; Words(from); } };
                return new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { choose, name } };
            case "path": return Text(text, Words, field.Title, "/etc/nginx/nginx.conf");
            case "tags": return Text(text, Words, field.Title, "role=web");
            case "service": return Text(text, Words, field.Title, "nginx");
            default: return Text(text, Words, field.Title);
        }
    }

    public static StackPanel Labelled(string label, FrameworkElement field) => Pane.Field(label, field);
}

/// <summary>A place for what is wrong with a field. Narrator says it when it appears.</summary>
internal sealed partial class FieldError : Grid
{
    private readonly TextBlock words = new() { Style = Paint.Style("FieldError"), Margin = new Thickness(0, 5, 0, 0) };

    public FieldError()
    {
        AutomationProperties.SetLiveSetting(words, AutomationLiveSetting.Polite);
        Children.Add(words);
        Visibility = Visibility.Collapsed;
    }

    public string? Text { get => words.Text; set { words.Text = value ?? ""; Visibility = words.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed; } }
}
