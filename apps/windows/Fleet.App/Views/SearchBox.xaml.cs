// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Input;

namespace Fleet.App.Views;

/// <summary>Finds a server, a playbook or something to do, from anywhere: Ctrl+K. It stands in the title bar, and its list opens as soon as somebody is in it.</summary>
public sealed partial class SearchBox : UserControl
{
    private DependencyObject? before;

    public SearchBox() => InitializeComponent();

    /// <summary>Everything that can be found.</summary>
    public Func<IEnumerable<Finding>>? Asked { get; set; }

    /// <summary>For the test.</summary>
    internal IReadOnlyList<Finding> Found { get; private set; } = [];
    internal bool IsOpen => Words.IsSuggestionListOpen;

    public void Open(string text)
    {
        before = FocusManager.GetFocusedElement(XamlRoot) as DependencyObject;
        Words.Text = text;
        Words.Focus(FocusState.Programmatic);
        Look();
    }

    public void Close()
    {
        Words.IsSuggestionListOpen = false;
        if (Words.Text.Length > 0) Words.Text = "";
        (before as Control)?.Focus(FocusState.Programmatic);
        before = null;
    }

    private void Look()
    {
        var words = Words.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        bool Fits(Finding f) => Array.TrueForAll(words, w => f.Known.Contains(w, StringComparison.CurrentCultureIgnoreCase));
        List<Finding> all = [.. Asked?.Invoke() ?? []];
        List<Finding> servers = [.. all.Where(f => f.Kind == FindingKind.Server && Fits(f)).OrderBy(f => words.Length == 0 ? f.Health == Health.Ok : !f.Title.StartsWith(words[0], StringComparison.CurrentCultureIgnoreCase)).Take(5)];
        var first = words.Length > 0 ? servers.FirstOrDefault() : null;
        List<Finding> shown =
        [
            .. servers,
            // What can be done with the one that was found comes right after it.
            .. all.Where(f => f.Kind == FindingKind.OnServer && f.Server == first?.Title).Take(8),
            // Words can also be about both: "restart web".
            .. words.Length > 1 ? all.Where(f => f.Kind == FindingKind.OnServer && Fits(f) && f.Server != first?.Title).Take(5) : [],
            .. all.Where(f => f.Kind == FindingKind.Else && Fits(f)).Take(servers.Count == 0 ? 10 : 6),
        ];
        if (shown.Count == 0) shown.Add(new(FindingKind.Else, "\uE721", "Nothing goes by this name", "", () => { }));
        Found = shown;
        Words.ItemsSource = shown;
        Words.IsSuggestionListOpen = true;
    }

    private void Typed(AutoSuggestBox sender, AutoSuggestBoxTextChangedEventArgs args) { if (args.Reason == AutoSuggestionBoxTextChangeReason.UserInput) Look(); }

    /// <summary>Somebody clicked into it: then it shows at once what there is.</summary>
    private void Entered(object sender, RoutedEventArgs args) { if (!Words.IsSuggestionListOpen && args.OriginalSource is TextBox { FocusState: FocusState.Pointer }) Look(); }

    private void Chosen(AutoSuggestBox sender, AutoSuggestBoxQuerySubmittedEventArgs args)
    {
        if ((args.ChosenSuggestion ?? Found.FirstOrDefault()) is not Finding finding) return;
        Close();
        finding.Do();
    }
}
