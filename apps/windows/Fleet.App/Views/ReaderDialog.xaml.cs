// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Input;

namespace Fleet.App.Views;

/// <summary>A text file on a server: its beginning to read, and all of it to change.</summary>
public sealed partial class ReaderDialog : ContentDialog, Controls.IDrawn
{
    private enum Step { Read, Change, Leave, Replace }

    private readonly IFiles? client;
    private readonly string server = "";
    private readonly FileEntry? entry;
    private Step step;
    private string troubleInk = "InkText";
    private bool isBusy;
    /// <summary>The file as it was read to change it, and by what to recognise it.</summary>
    private TextEdit? edit;
    private string read = "";

    public ReaderDialog(IFiles client, string server, FileEntry entry)
    {
        (this.client, this.server, this.entry) = (client, server, entry);
        InitializeComponent();
        Loaded += (_, _) => Fit();
        Title = entry.Shown;
        Words.TextChanged += (_, _) => { if (step == Step.Change) ShowStep(); };
        Closing += Press;
        KeyboardAccelerator save = new() { Key = Windows.System.VirtualKey.S, Modifiers = Windows.System.VirtualKeyModifiers.Control };
        save.Invoked += (_, args) => { args.Handled = true; if (step == Step.Change && IsPrimaryButtonEnabled) Save(inPlace: false); };
        KeyboardAccelerators.Add(save);
        Look();
    }

    /// <summary>Whether something was saved.</summary>
    public bool HasSaved { get; private set; }
    private string Where => server.Length > 0 ? server : "this PC";
    private bool IsChanged => edit?.IsChanged(Words.Text) == true;

    /// <summary>
    /// The buttons mean something else in each step, and there can be no second dialog above this one.
    /// So it only closes when somebody has read enough, and never with something that is not saved.
    /// </summary>
    private void Press(ContentDialog sender, ContentDialogClosingEventArgs args)
    {
        if (step == Step.Read && args.Result == ContentDialogResult.None) return;
        args.Cancel = true;
        if (isBusy) return;
        var isYes = args.Result == ContentDialogResult.Primary;
        switch (step)
        {
            case Step.Read: Begin(); break;
            case Step.Change when isYes: Save(inPlace: false); break;
            case Step.Change when IsChanged: Turn(Step.Leave, "What you changed is not saved yet. Leave without saving?"); break;
            case Step.Change: Look(); break;
            case Step.Leave when isYes: Look(); break;
            case Step.Leave: Turn(Step.Change); break;
            case Step.Replace when isYes: Save(inPlace: true); break;
            default: Turn(Step.Change); break;
        }
    }

    public void Redraw() => Trouble.Foreground = Controls.Paint.Brush(troubleInk);

    private void Turn(Step now, string trouble = "", string ink = "InkText")
    {
        (step, troubleInk) = (now, ink);
        (Trouble.Text, Trouble.Foreground, Trouble.Visibility) = (trouble, Controls.Paint.Brush(ink), trouble.Length > 0 ? Visibility.Visible : Visibility.Collapsed);
        ShowStep();
        if (now == Step.Change) Words.Focus(FocusState.Programmatic);
    }

    private void ShowStep()
    {
        // Escape is the second one, so that one never loses anything.
        (PrimaryButtonText, CloseButtonText) = step switch
        {
            Step.Read => (Words.Visibility == Visibility.Visible ? "Change" : "", "Done"),
            Step.Change => ("Save", "Cancel"),
            Step.Leave => ("Leave without saving", "Keep on changing it"),
            _ => ("Write over it", "Cancel"),
        };
        DefaultButton = step == Step.Change ? ContentDialogButton.Primary : ContentDialogButton.Close;
        Words.IsReadOnly = step != Step.Change || isBusy;
        IsPrimaryButtonEnabled = !isBusy && step switch { Step.Read => entry!.Size <= FileEntry.MostText, Step.Change => IsChanged, _ => true };
        Facts.Text = step == Step.Read ? $"{(server.Length > 0 ? server : "This PC")}, {Numbers.Bytes(entry!.Size)}{(isCut ? ", the first 256 KB" : "")}{(entry.Size > FileEntry.MostText ? ". Files up to 2 MB can be changed here" : "")}" : $"On {Where}{(IsChanged ? ", not saved yet" : "")}";
    }

    private bool isCut;

    /// <summary>Does something with the server, and says what is wrong when it does not work.</summary>
    private async void Try(Func<Task> work)
    {
        isBusy = true;
        ShowStep();
        try { await work(); }
        catch (FleetError wrong) when (wrong.Code == "cannot_replace") { isBusy = false; Turn(Step.Replace, "The server cannot swap this file in one go. If the connection breaks meanwhile, the file can be incomplete. Write over the file itself?"); }
        catch (FleetError wrong) when (wrong.Code == "conflict") { isBusy = false; Turn(step, "Somebody else has changed this file since you opened it, so nothing was saved. Copy what you need, and open it again", "InkRed"); }
        catch (FleetError wrong) { isBusy = false; Turn(step, wrong.Message, "InkRed"); }
        finally { isBusy = false; ShowStep(); }
    }

    /// <summary>All of it, to change it.</summary>
    private void Begin() => Try(async () =>
    {
        var file = await client!.ReadText(server, entry!.Path);
        TextEdit now = new(file.Content);
        if (now.IsMixed) throw new FleetError(0, "mixed", "The lines of this file end in different ways, which would be lost here. Change it in a shell or in a program on this PC");
        var before = Words.Text;
        Words.Text = now.Shown;
        if (!now.Fits(Words.Text)) { Words.Text = before; throw new FleetError(0, "characters", "This file has characters that would be lost here. Change it in a shell or in a program on this PC"); }
        (edit, read) = (now, file.Sha256);
        isBusy = false;
        Turn(Step.Change);
    });

    private void Save(bool inPlace) => Try(async () =>
    {
        await client!.WriteText(server, entry!.Path, edit!.Back(Words.Text), read, inPlace);
        HasSaved = true;
        MainWindow.Current.Model.Notice = new($"Saved on {Where}");
        await Show();
    });

    /// <summary>Its beginning, to read it.</summary>
    private async void Look()
    {
        try { await Show(); }
        catch (FleetError problem) { Say("This file can’t be shown", problem.Message); }
    }

    private async Task Show()
    {
        (edit, step) = (null, Step.Read);
        var file = await client!.Preview(server, entry!.Path);
        isCut = file.Truncated;
        if (file.Binary) { Say("Not a text file", "Download it to open it on this PC."); ShowStep(); return; }
        (Words.Text, Words.Visibility, Busy.IsActive) = (file.Content, Visibility.Visible, false);
        isBusy = false;
        Turn(Step.Read);
    }

    /// <summary>For the pictures: as if this had been read, and changed when there is something else.</summary>
    internal static ReaderDialog Pretend(string server, FileEntry entry, string content, string? typed) => new(server, entry, content, typed);
    private ReaderDialog(string server, FileEntry entry, string content, string? typed)
    {
        (this.server, this.entry) = (server, entry);
        InitializeComponent();
        Loaded += (_, _) => Fit();
        Title = entry.Shown;
        TextEdit now = new(content);
        (Words.Text, Words.Visibility, Busy.IsActive) = (typed ?? now.Shown, Visibility.Visible, false);
        if (typed is not null) edit = now;
        Turn(typed is null ? Step.Read : Step.Change);
    }

    /// <summary>A file of the app itself.</summary>
    public ReaderDialog(string title, string file)
    {
        InitializeComponent();
        Loaded += (_, _) => Fit();
        (Title, Facts.Visibility) = (title, Visibility.Collapsed);
        try { (Words.Text, Words.Visibility, Busy.IsActive) = (File.ReadAllText(file), Visibility.Visible, false); }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { Say("This file is missing", "Download the app again."); }
    }

    /// <summary>A text that is here already.</summary>
    public static ReaderDialog Of(string title, string text, string wrong, Func<string, Task<string?>> save)
    {
        var dialog = new ReaderDialog(title, "", isText: true);
        dialog.Words.Text = text.ReplaceLineEndings("\r");
        dialog.Words.IsReadOnly = false;
        void Say(string? words) => (dialog.Facts.Text, dialog.Facts.Style, dialog.Facts.Visibility) = (words ?? "", Controls.Paint.Style("FieldError"), string.IsNullOrEmpty(words) ? Visibility.Collapsed : Visibility.Visible);
        Say(wrong);
        (dialog.PrimaryButtonText, dialog.CloseButtonText, dialog.IsPrimaryButtonEnabled) = ("Save", "Close", false);
        dialog.Words.TextChanged += (_, _) => dialog.IsPrimaryButtonEnabled = true;
        dialog.PrimaryButtonClick += async (_, args) =>
        {
            var wait = args.GetDeferral();
            if (await save(dialog.Words.Text.ReplaceLineEndings("\n")) is { } problem) { args.Cancel = true; Say(problem); }
            wait.Complete();
        };
        return dialog;
    }

    private ReaderDialog(string title, string _, bool isText)
    {
        InitializeComponent();
        Loaded += (_, _) => Fit();
        (Title, Facts.Visibility, Words.Visibility, Busy.IsActive) = (title, Visibility.Collapsed, isText ? Visibility.Visible : Visibility.Collapsed, false);
    }

    /// <summary>In a low window the text gets less room, so that the buttons stay in sight.</summary>
    private void Fit() => Box.Height = Math.Clamp(XamlRoot.Size.Height - 290, 140, 520);

    private void Say(string title, string text) => (NothingTitle.Text, NothingText.Text, Nothing.Visibility, Busy.IsActive) = (title, text, Visibility.Visible, false);
}
